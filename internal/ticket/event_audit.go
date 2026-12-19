package ticket

import (
	"context"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// EventAuditor opens the Team audit row of an operation another package
// runs on an Event's Tickets (a raffle, docs/raffle.md) on the basis the
// ticket operators' rows take: privileged (ticket:manage or event:manage),
// else a Leader of the Event's team or of one above it, else the Event's
// editor through its team. The ticket service is one; the row is opened
// with the actor the request carries (teamaudit.WithActor), and without
// one it is refused (teamaudit.ErrUnavailable).
type EventAuditor interface {
	BeginEventAudit(ctx context.Context, p authz.Principal, ev event.Event, action teamaudit.Action) (*EventAudit, error)
}

// EventAudit is an open row of BeginEventAudit; a nil one records nothing
// (no audit writer, a test).
type EventAudit struct {
	s      *service
	record *auditRecord
}

// BeginEventAudit opens action's row about ev, no one Ticket.
func (s *service) BeginEventAudit(ctx context.Context, p authz.Principal, ev event.Event, action teamaudit.Action) (*EventAudit, error) {
	if ev.OwnerTeam == "" && action.IsEventMessage() {
		return s.beginClubMessageAudit(ctx, p, ev, action)
	}
	record, err := s.beginTicketAuditBasis(ctx, p, ev, action, uuid.Nil, s.privilegedOperator(p), true)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, nil
	}
	return &EventAudit{s: s, record: record}, nil
}

// A club Event has no target Group. Only a Co-organizer team leader has
// a Group to record as the basis of their message.
func (s *service) beginClubMessageAudit(ctx context.Context, p authz.Principal, ev event.Event, action teamaudit.Action) (*EventAudit, error) {
	if s.audit == nil {
		return nil, nil
	}
	actor, ok := teamaudit.ActorFrom(ctx)
	if !ok || actor.ID == uuid.Nil || actor.ID.String() != p.ID || ev.ID == uuid.Nil {
		return nil, teamaudit.ErrUnavailable
	}
	r := eventResource(ev, authz.TypeEvent)
	actor.Basis, actor.ViaGroupID = teamaudit.BasisEventEditor, ""
	switch s.authz.EventVia(p, r) {
	case authz.ViaPrivileged:
		actor.Basis = teamaudit.BasisPrivileged
	case authz.ViaCoPerson:
		// An editor in their own right.
	case authz.ViaCoTeam:
		// Resolve a leader's actual Group or fail closed. An ordinary
		// member can also edit when the team opens management to members.
		for i := range r.CoOwnerTeams {
			r.CoOwnerTeams[i].MembersManage = false
		}
		if s.authz.EventVia(p, r) == authz.ViaCoTeam {
			if s.teams == nil {
				return nil, teamaudit.ErrUnavailable
			}
			via, err := s.coLeaderVia(ctx, p, ev)
			if err != nil {
				return nil, teamaudit.ErrUnavailable
			}
			actor.Basis, actor.ViaGroupID = teamaudit.BasisLeader, via
		}
	default:
		return nil, teamaudit.ErrUnavailable
	}
	after := teamaudit.State{EventID: ev.ID.String()}
	id, err := s.audit.Begin(ctx, teamaudit.Record{Actor: actor, Action: action, After: &after})
	if err != nil {
		return nil, err
	}
	return &EventAudit{s: s, record: &auditRecord{id: id, after: after}}, nil
}

// Finish writes the row's outcome: ok, or failed when err is set; set adds
// what the operation did to the row's after.
func (a *EventAudit) Finish(ctx context.Context, err error, set func(*teamaudit.State)) {
	if a == nil || a.record == nil {
		return
	}
	outcome, code := teamaudit.OutcomeOK, ""
	if err != nil {
		outcome, code = teamaudit.OutcomeFailed, "failed"
	}
	after := a.record.after
	if set != nil {
		set(&after)
	}
	if ferr := a.s.audit.Finish(ctx, a.record.id, outcome, code, &after); ferr != nil {
		a.s.logger.Printf("tickets: audit record %s stays pending", a.record.id)
	}
}
