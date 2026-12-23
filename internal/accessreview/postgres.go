package accessreview

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

// PostgresStore keeps the reviews in access_reviews and their items in
// access_review_items.
//
// A write that takes several locks takes them in one order, as account
// erasure does: the people's account locks, the review's row, its items.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore builds the store over pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

const (
	lockSQL   = `SELECT pg_try_advisory_lock(hashtextextended('core-backend access reviews', 0))`
	unlockSQL = `SELECT pg_advisory_unlock(hashtextextended('core-backend access reviews', 0))`
)

// Lock takes the job's session lock; false when another replica holds it.
// The release gives it back before the connection closes, which would only
// end the session a moment later.
func (s *PostgresStore) Lock(ctx context.Context) (func(), bool, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	end := func(unlock bool) {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if unlock {
			_, _ = conn.Exec(closeCtx, unlockSQL)
		}
		_ = conn.Hijack().Close(closeCtx)
	}
	var locked bool
	if err := conn.QueryRow(ctx, lockSQL).Scan(&locked); err != nil || !locked {
		end(false)
		return nil, false, err
	}
	return func() { end(true) }, true, nil
}

const reviewColumns = `id, kind, season_id, scopes, dry_run, opens_at, closes_at, status, created_by, created_at,
	opened_at, missing_apps, checked_at, closed_at, summary, COALESCE(last_notice, '')`

func scanReview(row pgx.Row) (Review, error) {
	var r Review
	var summary []byte
	err := row.Scan(&r.ID, &r.Kind, &r.SeasonID, &r.Scopes, &r.DryRun, &r.OpensAt, &r.ClosesAt, &r.Status, &r.CreatedBy, &r.CreatedAt,
		&r.OpenedAt, &r.MissingApps, &r.CheckedAt, &r.ClosedAt, &summary, &r.LastNotice)
	if errors.Is(err, pgx.ErrNoRows) {
		return Review{}, ErrNotFound
	}
	if err == nil && summary != nil {
		r.Summary = &Summary{}
		err = json.Unmarshal(summary, r.Summary)
	}
	return r, err
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (Review, error) {
	return scanReview(s.pool.QueryRow(ctx, `SELECT `+reviewColumns+` FROM access_reviews WHERE id = $1`, id))
}

// Running is the review that is not closed; ErrNotFound when there is none.
func (s *PostgresStore) Running(ctx context.Context) (Review, error) {
	return scanReview(s.pool.QueryRow(ctx, `SELECT `+reviewColumns+` FROM access_reviews WHERE status <> 'closed'`))
}

// List is every review, the newest first.
func (s *PostgresStore) List(ctx context.Context) ([]Review, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+reviewColumns+` FROM access_reviews ORDER BY opens_at DESC, id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Review, error) { return scanReview(row) })
}

// Create starts r in opening; false when another review runs or the season
// has had its own.
func (s *PostgresStore) Create(ctx context.Context, r Review) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO access_reviews (id, kind, season_id, scopes, dry_run, opens_at, closes_at, status, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'opening', $8, $9)
		ON CONFLICT DO NOTHING`,
		r.ID, string(r.Kind), r.SeasonID, scopeNames(r.Scopes), r.DryRun, r.OpensAt, r.ClosesAt, r.CreatedBy, r.CreatedAt)
	if subjectlock.IsInactiveAccountReference(err) {
		return false, identity.ErrForbidden
	}
	return tag.RowsAffected() == 1, err
}

func scopeNames(scopes []Scope) []string {
	out := make([]string, len(scopes))
	for i, scope := range scopes {
		out[i] = string(scope)
	}
	return out
}

// Open writes the items of an opening review and opens it, in one
// transaction: a review never has a part of its list. Someone whose account
// is erased or being erased is left out; their account lock, which a
// deletion request takes too, keeps a request made meanwhile waiting, so its
// erasure finds the item. missing are the apps left out. It answers how many
// items were written, and false when the review was closed meanwhile.
func (s *PostgresStore) Open(ctx context.Context, id uuid.UUID, items []Item, missing []string, now time.Time) (int, bool, error) {
	n := len(items)
	people := make([]uuid.UUID, n)
	scopes, clients, roles := make([]string, n), make([]*string, n), make([]*string, n)
	groups, paths := make([]*uuid.UUID, n), make([]*string, n)
	for i := range items {
		item := &items[i]
		people[i], scopes[i] = item.UserID, string(item.Scope)
		if item.Scope == ScopeAppAssignment {
			clients[i], roles[i] = &item.ClientID, &item.Role
		} else {
			groups[i], paths[i] = item.GroupID, &item.GroupPath
		}
	}
	written, opened := 0, false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := subjectlock.LockMany(ctx, tx, people...); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE access_reviews SET status = 'open', opened_at = $2, checked_at = $2, missing_apps = $3
			WHERE id = $1 AND status = 'opening'`, id, now, missing)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		opened = true
		tag, err = tx.Exec(ctx, `
			INSERT INTO access_review_items (id, review_id, scope, group_id, group_path, client_id, role_name, user_id)
			SELECT gen_random_uuid(), $1, i.scope, i.group_id, i.group_path, i.client_id, i.role_name, i.user_id
			FROM unnest($2::text[], $3::uuid[], $4::text[], $5::text[], $6::text[], $7::uuid[])
				AS i(scope, group_id, group_path, client_id, role_name, user_id)
			WHERE NOT EXISTS (SELECT 1 FROM users u WHERE u.id = i.user_id AND u.account_state <> 'active')
			  AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id = i.user_id)
			ON CONFLICT DO NOTHING`, id, scopes, groups, paths, clients, roles, people)
		written = int(tag.RowsAffected())
		return err
	})
	return written, opened && err == nil, err
}

// AddMissing adds to the review's missing apps the clients Keycloak has no
// more.
func (s *PostgresStore) AddMissing(ctx context.Context, id uuid.UUID, clients []string) error {
	if len(clients) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE access_reviews
		SET missing_apps = missing_apps || ARRAY(SELECT c FROM unnest($2::text[]) AS c WHERE c <> ALL (missing_apps))
		WHERE id = $1`, id, clients)
	return err
}

// Checked records what a comparison with Keycloak found: the items whose
// membership or assignment ended, and the Groups under a new path. An item
// once gone stays gone.
func (s *PostgresStore) Checked(ctx context.Context, id uuid.UUID, gone, removed []uuid.UUID, paths map[uuid.UUID]string, now time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE access_reviews SET checked_at = $2 WHERE id = $1`, id, now); err != nil {
			return err
		}
		// All of them in Decide's order first, a moved Group's too.
		if _, err := tx.Exec(ctx, `SELECT id FROM access_review_items WHERE review_id = $1 AND (id = ANY($2) OR group_id = ANY($3))
			ORDER BY id FOR UPDATE`, id, gone, keys(paths)); err != nil {
			return err
		}
		if err := markGone(ctx, tx, gone, removed, now); err != nil {
			return err
		}
		for group, path := range paths {
			if _, err := tx.Exec(ctx, `UPDATE access_review_items SET group_path = $3
				WHERE review_id = $1 AND group_id = $2 AND group_path <> $3`, id, group, path); err != nil {
				return err
			}
		}
		return nil
	})
}

// MarkGone records that the items' memberships or assignments ended;
// removed are those of them the review itself ended.
func (s *PostgresStore) MarkGone(ctx context.Context, items, removed []uuid.UUID, now time.Time) error {
	return markGone(ctx, s.pool, items, removed, now)
}

func markGone(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, items, removed []uuid.UUID, now time.Time) error {
	if len(items) == 0 {
		return nil
	}
	// In Decide's order, or the two could each wait for the other.
	_, err := db.Exec(ctx, `UPDATE access_review_items i SET gone_at = $2,
			apply_outcome = CASE WHEN i.id = ANY($3) THEN 'removed' ELSE i.apply_outcome END,
			applied_at = CASE WHEN i.id = ANY($3) THEN COALESCE(i.applied_at, $2) ELSE i.applied_at END
		FROM (SELECT id FROM access_review_items WHERE id = ANY($1) AND gone_at IS NULL ORDER BY id FOR UPDATE) AS found
		WHERE i.id = found.id`, items, now, removed)
	return err
}

// StopAnswers moves an open review to closing: at its last moment, or at
// now when someone closes it early. false when it is not open.
func (s *PostgresStore) StopAnswers(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE access_reviews SET status = 'closing', closes_at = LEAST(closes_at, $2)
		WHERE id = $1 AND status = 'open'`, id, now)
	return tag.RowsAffected() == 1, err
}

// Close ends a review that is in from, with what stays of it and the mails
// that say so, in one transaction; false when it is not in from.
func (s *PostgresStore) Close(ctx context.Context, id uuid.UUID, from Status, summary *Summary, mails []Mail, now time.Time) (bool, error) {
	var kept []byte
	if summary != nil {
		var err error
		if kept, err = json.Marshal(summary); err != nil {
			return false, err
		}
	}
	closed := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockRecipients(ctx, tx, mails); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE access_reviews SET status = 'closed', closed_at = $3, summary = $4
			WHERE id = $1 AND status = $2`, id, string(from), now, kept)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		closed = true
		_, err = insertMails(ctx, tx, mails)
		return err
	})
	return closed && err == nil, err
}

const (
	itemColumns = `id, scope, group_id, COALESCE(group_path, ''), COALESCE(client_id, ''), COALESCE(role_name, ''),
		user_id, COALESCE(decision, ''), decided_by, decided_at, gone_at, COALESCE(apply_outcome, ''), apply_attempts, applied_at`
	// itemOrder lists the items by scope, then Group path or app, then role.
	itemOrder = `array_position(ARRAY['team_member', 'role_group', 'app_assignment', 'admin'], scope),
		COALESCE(group_path, client_id), COALESCE(role_name, ''), id`
)

func scanItem(row pgx.CollectableRow) (Item, error) {
	var i Item
	err := row.Scan(&i.ID, &i.Scope, &i.GroupID, &i.GroupPath, &i.ClientID, &i.Role,
		&i.UserID, &i.Decision, &i.DecidedBy, &i.DecidedAt, &i.GoneAt, &i.Outcome, &i.Attempts, &i.AppliedAt)
	return i, err
}

// itemQuery picks a review's items.
type itemQuery struct {
	scope Scope
	group *uuid.UUID
	state State
	// teams, when not nil, keeps the team members of these Groups only.
	teams []uuid.UUID
	// caller's own items are undecided for state, whatever was answered.
	caller uuid.UUID
	after  *itemKey
	limit  int
}

// itemKey is an item's place in itemOrder.
type itemKey struct {
	Scope Scope     `json:"s"`
	Of    string    `json:"o"`
	Role  string    `json:"r"`
	ID    uuid.UUID `json:"i"`
}

func (i Item) key() itemKey {
	of := i.GroupPath
	if i.Scope == ScopeAppAssignment {
		of = i.ClientID
	}
	return itemKey{Scope: i.Scope, Of: of, Role: i.Role, ID: i.ID}
}

// Items are the review's items q picks, in itemOrder.
func (s *PostgresStore) Items(ctx context.Context, review uuid.UUID, q itemQuery) ([]Item, error) {
	after := itemKey{}
	if q.after != nil {
		after = *q.after
	}
	limit := &q.limit
	if q.limit <= 0 {
		limit = nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+itemColumns+` FROM access_review_items
		WHERE review_id = $1
		  AND ($2 = '' OR scope = $2)
		  AND ($3::uuid IS NULL OR group_id = $3)
		  AND CASE $4 WHEN 'gone' THEN gone_at IS NOT NULL
				WHEN 'undecided' THEN gone_at IS NULL AND (decision IS NULL OR user_id = $11)
				WHEN 'decided' THEN gone_at IS NULL AND decision IS NOT NULL AND user_id <> $11
				ELSE true END
		  AND ($5::uuid[] IS NULL OR (scope = 'team_member' AND group_id = ANY($5)))
		  AND ($6 = '' OR (`+itemOrder+`) > (
				array_position(ARRAY['team_member', 'role_group', 'app_assignment', 'admin'], $6), $7, $8, $9::uuid))
		ORDER BY `+itemOrder+` LIMIT $10`,
		review, string(q.scope), q.group, string(q.state), q.teams, string(after.Scope), after.Of, after.Role, after.ID, limit, q.caller)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanItem)
}

// ItemsByID are the review's items among ids; one that is not there (its
// person's account was erased) is left out.
func (s *PostgresStore) ItemsByID(ctx context.Context, review uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]Item, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+itemColumns+` FROM access_review_items WHERE review_id = $1 AND id = ANY($2)`, review, ids)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, scanItem)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]Item, len(items))
	for _, item := range items {
		out[item.ID] = item
	}
	return out, nil
}

// targetProgress is how a target's items stand for one caller.
type targetProgress struct {
	TargetCounts
	// own is how many of the undecided are the caller's own.
	own int
}

// Progress are the counts of the review's targets, in itemOrder. caller's
// own items count as undecided whatever was answered, and apart too; teams
// narrows as itemQuery's does.
func (s *PostgresStore) Progress(ctx context.Context, review, caller uuid.UUID, teams []uuid.UUID) ([]targetProgress, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT scope, group_id, COALESCE(group_path, ''), COALESCE(client_id, ''),
		       count(*) FILTER (WHERE gone_at IS NULL AND decision = 'keep' AND user_id <> $2),
		       count(*) FILTER (WHERE gone_at IS NULL AND decision = 'remove' AND apply_outcome IS NULL AND user_id <> $2),
		       count(*) FILTER (WHERE gone_at IS NULL AND (decision IS NULL OR user_id = $2)),
		       count(*) FILTER (WHERE gone_at IS NOT NULL AND (apply_outcome IS DISTINCT FROM 'removed' OR user_id = $2)),
		       count(*) FILTER (WHERE apply_outcome = 'removed' AND user_id <> $2),
		       count(*) FILTER (WHERE gone_at IS NULL AND starts_with(apply_outcome, 'skipped_') AND user_id <> $2),
		       count(*) FILTER (WHERE gone_at IS NULL AND apply_outcome = 'failed' AND user_id <> $2),
		       count(*) FILTER (WHERE gone_at IS NULL AND user_id = $2)
		FROM access_review_items
		WHERE review_id = $1 AND ($3::uuid[] IS NULL OR (scope = 'team_member' AND group_id = ANY($3)))
		GROUP BY scope, group_id, group_path, client_id
		ORDER BY array_position(ARRAY['team_member', 'role_group', 'app_assignment', 'admin'], scope), COALESCE(group_path, client_id)`,
		review, caller, teams)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (targetProgress, error) {
		var t targetProgress
		err := row.Scan(&t.Scope, &t.GroupID, &t.GroupPath, &t.ClientID, &t.Keep, &t.Remove, &t.Undecided, &t.Gone, &t.Removed, &t.Skipped, &t.Failed, &t.own)
		return t, err
	})
}

// Decide writes by's answers, all in one transaction, and answers which were
// written: an item gone meanwhile keeps what it had. The review's row is
// held, so an answer is either in before the review closes or refused; two
// reviewers' answers to one item go one after the other and the later one
// stays, with its reviewer.
func (s *PostgresStore) Decide(ctx context.Context, review, by uuid.UUID, answers map[uuid.UUID]Decision, now time.Time) (map[uuid.UUID]bool, error) {
	ids, decisions := make([]uuid.UUID, 0, len(answers)), make([]string, 0, len(answers))
	for id, decision := range answers {
		ids, decisions = append(ids, id), append(decisions, string(decision))
	}
	written := map[uuid.UUID]bool{}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := subjectlock.Lock(ctx, tx, by); err != nil {
			return err
		}
		r, err := scanReview(tx.QueryRow(ctx, `SELECT `+reviewColumns+` FROM access_reviews WHERE id = $1 FOR SHARE`, review))
		if err != nil {
			return err
		}
		if err := r.takesAnswers(now); err != nil {
			return err
		}
		// Rows are locked in one order, or two reviewers saving the same
		// Team could each wait for the other.
		if _, err := tx.Exec(ctx, `SELECT id FROM access_review_items WHERE review_id = $1 AND id = ANY($2) ORDER BY id FOR UPDATE`, review, ids); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			UPDATE access_review_items i SET decision = a.decision, decided_by = $4, decided_at = $5
			FROM unnest($2::uuid[], $3::text[]) AS a(id, decision)
			WHERE i.review_id = $1 AND i.id = a.id AND i.gone_at IS NULL
			RETURNING i.id`, review, ids, decisions, by, now)
		if err != nil {
			return err
		}
		done, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		for _, id := range done {
			written[id] = true
		}
		return err
	})
	if subjectlock.IsInactiveAccountReference(err) {
		return nil, identity.ErrForbidden
	}
	return written, err
}
