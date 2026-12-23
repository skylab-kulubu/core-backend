package accessreview

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

const (
	// maxTries is how often the job tries a removal Keycloak fails, retryIn
	// apart: at the close and once a day later.
	maxTries = 2
	retryIn  = 23 * time.Hour
	// ApplyWithin is how long after a review closed its answers are still
	// carried out: core turned off for longer does not come back to act on
	// what was said weeks ago.
	ApplyWithin = 7 * 24 * time.Hour
	// MaxApply and applyBudget bound one early apply request: no removal is
	// begun after either.
	MaxApply    = 50
	applyBudget = 20 * time.Second
	// turnWait is how long an early apply waits for the job to finish.
	turnWait = 5 * time.Second
	// storeTimeout bounds writing what became of a removal, which is written
	// even when the run is being stopped.
	storeTimeout = 5 * time.Second
)

// errPaced: whoever gave the answers has made as many changes as one Leader
// may in a minute.
var errPaced = errors.New("accessreview: too many changes in one name for now")

// carryOut acts on the remove answers of a review that closed, one by one,
// and reports whether nothing is left to try. An answer keep and an item
// without one are not looked at. A run cut short leaves the rest to the next
// one, and the removal it was at to the next day's try.
func (s *Service) carryOut(ctx context.Context, review Review) (bool, error) {
	now := s.now()
	if now.After(review.ClosesAt.Add(ApplyWithin)) {
		n, err := s.config.Store.GiveUp(ctx, review.ID, now)
		if err == nil && n > 0 {
			s.logf("access reviews: WARN review=%s closed too long ago: answers not carried out=%d", review.ID, n)
			s.applied(OutcomeFailed, n)
		}
		return err == nil, err
	}
	if review.CheckedAt == nil || review.CheckedAt.Before(review.ClosesAt) || now.Sub(*review.CheckedAt) >= compareEvery {
		// Who left meanwhile is gone, and a Group is where it is now.
		if err := s.compare(ctx, review); err != nil {
			return false, err
		}
	}
	items, err := s.config.Store.Due(ctx, review.ID, now.Add(-retryIn))
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := s.carryOutOne(ctx, review, item); err != nil {
			return false, err
		}
	}
	waiting, err := s.config.Store.Waiting(ctx, review.ID)
	if err == nil && waiting > 0 {
		s.logf("access reviews: review=%s removals tried again tomorrow=%d", review.ID, waiting)
	}
	return err == nil && waiting == 0, err
}

// carryOutOne acts on one answer in the name of whoever gave it, with the
// rights they have now, and records what became of it. The error is one that
// stops the run; a removal that failed is recorded and is none.
func (s *Service) carryOutOne(ctx context.Context, review Review, item Item) error {
	claimed, err := s.config.Store.Try(ctx, item.ID, s.now())
	if err != nil || !claimed {
		return err
	}
	outcome, cause := OutcomeLostRight, error(nil)
	if item.DecidedBy != nil {
		var p authz.Principal
		if p, cause = s.memberships.PrincipalFor(ctx, *item.DecidedBy); errors.Is(cause, identity.ErrForbidden) {
			cause = nil
		} else if cause != nil {
			outcome = OutcomeFailed
		} else {
			outcome, cause = s.act(teamaudit.WithActor(ctx, teamaudit.Actor{
				ID: *item.DecidedBy, Basis: teamaudit.BasisPrivileged, Client: teamaudit.SystemAccessReview, CorrelationID: review.ID.String(),
			}), p, review, item)
		}
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if errors.Is(cause, errPaced) {
		if err := s.config.Store.Untry(writeCtx, item); err != nil {
			return err
		}
		return errPaced
	}
	if err := s.config.Store.Applied(writeCtx, item.ID, outcome, s.now()); err != nil {
		return err
	}
	s.applied(outcome, 1)
	if outcome != OutcomeRemoved && outcome != OutcomeGone {
		s.logf("access reviews: review=%s item=%s not carried out: %s (%s)", review.ID, item.ID, outcome, errorCode(cause))
	}
	return ctx.Err()
}

// act takes item's person out of its Group, or its app role off them, for p,
// who may still answer it. ctx carries the actor the Team audit record
// names. Every doubt leaves the person where they are. The error says why an
// outcome is OutcomeFailed; errPaced comes with none.
func (s *Service) act(ctx context.Context, p authz.Principal, review Review, item Item) (Outcome, error) {
	caller, err := uuid.Parse(p.ID)
	if err != nil {
		return OutcomeLostRight, nil
	}
	right, err := (&rights{s: s, p: p, caller: caller, groups: map[uuid.UUID]groupRight{}}).to(ctx, item)
	switch {
	case err != nil:
		return OutcomeFailed, err
	case right.gone:
		// The job, which reads every Group, says whether it was deleted.
		return OutcomeFailed, identity.ErrNotFound
	case right.code != "":
		return OutcomeLostRight, nil
	}
	if outcome, err := s.changed(ctx, review, item); outcome != "" || err != nil {
		return outcome, err
	}
	if item.Scope == ScopeAdmin {
		if stays, err := s.adminStays(ctx, item.UserID); err != nil {
			return OutcomeFailed, err
		} else if !stays {
			return OutcomeLastAdmin, nil
		}
	}
	ctx = teamaudit.WithVia(ctx, teamaudit.ViaAccessReview)
	if item.GroupID != nil {
		err = s.memberships.RemoveDirectMember(ctx, p, item.GroupID.String(), item.UserID)
	} else {
		err = s.memberships.UnassignApp(ctx, p, item.ClientID, identity.AppAssignmentInput{Type: identity.AppTargetUser, ID: item.UserID.String(), Role: item.Role})
	}
	var refused *identity.DelegationError
	switch {
	case err == nil:
		return OutcomeRemoved, nil
	case errors.Is(err, identity.ErrAppNotAssigned):
		return OutcomeGone, nil
	case errors.Is(err, identity.ErrNotFound):
		// Not there, or a 404 that is not Keycloak's: read who is.
		if present, rerr := s.read(ctx, []Item{item}); rerr != nil || !present.lacks(item) {
			return OutcomeFailed, err
		}
		return OutcomeGone, nil
	case errors.As(err, &refused) && refused.Status == http.StatusTooManyRequests:
		return "", errPaced
	case errors.Is(err, identity.ErrForbidden), errors.As(err, &refused) && refused.Status == http.StatusForbidden:
		return OutcomeLostRight, nil
	}
	return OutcomeFailed, err
}

// changed says why item's answer no longer speaks of what is there: the
// person became a manager since the review opened, their Group makes its
// members managers now, or someone added them again after the answer. Empty
// when it does.
func (s *Service) changed(ctx context.Context, review Review, item Item) (Outcome, error) {
	if item.GroupID != nil && s.config.Rules.management(item.GroupPath) {
		return OutcomeNowManagement, nil
	}
	since, err := s.since(ctx, []Item{item})
	if err != nil {
		return OutcomeFailed, err
	}
	if at := since[item.ID]; at != nil && item.DecidedAt != nil && at.After(*item.DecidedAt) {
		return OutcomeAddedAgain, nil
	}
	groups, err := s.config.Directory.GroupsForUser(ctx, item.UserID)
	if err != nil {
		return OutcomeFailed, err
	}
	var managed []uuid.UUID
	for _, g := range groups {
		if id, err := uuid.Parse(g.ID); err == nil && s.config.Rules.management(g.Path) {
			managed = append(managed, id)
		}
	}
	if len(managed) == 0 || s.config.History == nil || review.OpenedAt == nil {
		return "", nil
	}
	adds, err := s.config.History.LastMemberAdds(ctx, managed, []uuid.UUID{item.UserID})
	if err != nil {
		return OutcomeFailed, err
	}
	if slices.ContainsFunc(adds, func(add teamaudit.MemberAdd) bool { return add.At.After(*review.OpenedAt) }) {
		return OutcomeNowManagement, nil
	}
	return "", nil
}

// adminStays reports whether ADMIN keeps someone who can sign in once person
// is out of it, read now. Removals go one at a time (turn), so two of them
// never count on each other's person.
func (s *Service) adminStays(ctx context.Context, person uuid.UUID) (bool, error) {
	team, err := s.staff(ctx)
	if err != nil {
		return false, err
	}
	admins, err := team.root(ctx, adminLabel)
	return len(without(admins, person)) > 0, err
}

func (s *Service) applied(outcome Outcome, n int) {
	s.count(func() { s.outcomes[outcome] += int64(n) })
}

// NotApplied is a remove answer an early apply did not carry out, and why.
type NotApplied struct {
	ItemID  uuid.UUID `json:"itemId"`
	Outcome Outcome   `json:"outcome" enums:"skipped_reviewer_lost_right,skipped_now_management,skipped_added_again,skipped_last_admin,failed"`
} //	@name	AccessReviewNotApplied

// ApplyReceipt says what became of the caller's remove answers.
type ApplyReceipt struct {
	Removed int `json:"removed"`
	// Gone is how many had ended already.
	Gone int `json:"gone"`
	// NotApplied are left as they were; core tries them again when the
	// review closes.
	NotApplied []NotApplied `json:"notApplied"`
	// Remaining is how many the request did not come to: send it again.
	Remaining int `json:"remaining"`
} //	@name	AccessReviewApplyReceipt

// Apply carries out the caller's own remove answers before the review
// closes, in their name and with the rights they have now, at most MaxApply
// a request. An answer someone else gave last is not the caller's.
func (s *Service) Apply(ctx context.Context, p authz.Principal, id uuid.UUID) (ApplyReceipt, error) {
	caller, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || p.Product != "" {
		return ApplyReceipt{}, identity.ErrForbidden
	}
	if _, err := s.appliesNow(ctx, id); err != nil {
		return ApplyReceipt{}, err
	}
	release, err := s.turn(ctx)
	if err != nil {
		return ApplyReceipt{}, err
	}
	defer release()
	// It may have closed while this waited.
	review, err := s.appliesNow(ctx, id)
	if err != nil {
		return ApplyReceipt{}, err
	}
	mine, err := s.config.Store.RemovalsBy(ctx, id, caller)
	if err != nil {
		return ApplyReceipt{}, err
	}
	receipt := ApplyReceipt{NotApplied: []NotApplied{}}
	begun := time.Now()
	for i, itemID := range mine {
		if i == MaxApply || time.Since(begun) > applyBudget {
			receipt.Remaining = len(mine) - i
			break
		}
		// Read again: the answer may have been changed since.
		items, err := s.config.Store.ItemsByID(ctx, id, []uuid.UUID{itemID})
		if err != nil {
			return ApplyReceipt{}, err
		}
		item, ok := items[itemID]
		if !ok || item.GoneAt != nil || item.Decision != Remove || item.DecidedBy == nil || *item.DecidedBy != caller {
			continue
		}
		outcome, err := s.act(ctx, p, review, item)
		if errors.Is(err, errPaced) {
			receipt.Remaining = len(mine) - i
			break
		}
		if ctx.Err() != nil {
			return ApplyReceipt{}, ctx.Err()
		}
		switch outcome {
		case OutcomeRemoved, OutcomeGone:
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
			err := s.config.Store.Applied(writeCtx, itemID, outcome, s.now())
			cancel()
			if err != nil {
				return ApplyReceipt{}, err
			}
			s.applied(outcome, 1)
			if outcome == OutcomeRemoved {
				receipt.Removed++
			} else {
				receipt.Gone++
			}
		default:
			receipt.NotApplied = append(receipt.NotApplied, NotApplied{ItemID: itemID, Outcome: outcome})
			s.logf("access reviews: review=%s item=%s not carried out early: %s (%s)", id, itemID, outcome, errorCode(err))
		}
	}
	return receipt, nil
}

// appliesNow is the review when its answers may be carried out early: it
// takes answers and is no trial.
func (s *Service) appliesNow(ctx context.Context, id uuid.UUID) (Review, error) {
	review, err := s.config.Store.Get(ctx, id)
	if err != nil {
		return Review{}, err
	}
	if err := review.takesAnswers(s.now()); err != nil {
		return Review{}, err
	}
	if review.DryRun || s.config.Mode != ModeApply {
		return Review{}, errTrial
	}
	return review, nil
}

// turn takes the job's lock for a request, waiting for it a moment: people
// are taken out by one process at a time, and never while the job compares.
func (s *Service) turn(ctx context.Context) (func(), error) {
	deadline := time.Now().Add(turnWait)
	for {
		release, locked, err := s.config.Store.Lock(ctx)
		if err != nil || locked {
			return release, err
		}
		if time.Now().After(deadline) {
			return nil, errBusy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
