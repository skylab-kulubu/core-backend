package competition

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type PostgresStore struct {
	pool *pgxpool.Pool
	// tellResults: a first published version queues its notices
	// (NotifyResults).
	tellResults bool
}

// NotifyResults sets whether the people in a Competition are told that its
// result was published (docs/competitions.md "Telling the competitors"). Call
// it before the store serves.
func (s *PostgresStore) NotifyResults(on bool) { s.tellResults = on }

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

const competitionCols = `id, event_id, series_id, slug, name, description, entrant_mode, team_min, team_max, status, cancel_reason, public_results,
	created_by, archived_at, archived_by, created_at, updated_at, closed_at, composite`

const stageCols = `id, competition_id, position, name, strategy, config, config_version,
	starts_at, ends_at, created_at, updated_at, visibility, freeze_at, weight`

const entryCols = `id, competition_id, stage_id, entrant_id, source, value, occurred_at, recorded_at, import_id, external_rank,
	recorded_by, COALESCE(actor_basis, ''), replaces_id, revoked_at, revoked_by, revoke_reason, COALESCE(revoked_basis, ''),
	restores_id, COALESCE(restore_reason, ''), COALESCE(request_hash, ''), item_id, COALESCE(verdict, ''),
	subtasks`

func scanCompetition(row pgx.Row) (Competition, error) {
	var c Competition
	var status string
	err := row.Scan(&c.ID, &c.EventID, &c.SeriesID, &c.Slug, &c.Name, &c.Description, &c.EntrantMode, &c.TeamMin, &c.TeamMax, &status, &c.CancelReason,
		&c.PublicResults, &c.CreatedBy, &c.ArchivedAt, &c.ArchivedBy, &c.CreatedAt, &c.UpdatedAt, &c.closedAt, &c.Composite)
	c.Status = Status(status)
	c.Stages, c.ScorePresets = []Stage{}, []scoring.Points{}
	return c, err
}

func scanStage(row pgx.Row) (Stage, error) {
	var st Stage
	var config []byte
	err := row.Scan(&st.ID, &st.CompetitionID, &st.Position, &st.Name, &st.Strategy, &config, &st.ConfigVersion,
		&st.StartsAt, &st.EndsAt, &st.CreatedAt, &st.UpdatedAt, &st.Visibility, &st.FreezeAt, &st.Weight)
	st.Config = json.RawMessage(config)
	return st, err
}

func scanEntry(row pgx.Row) (Entry, error) {
	var e Entry
	var value *int64
	var subtasks []int64
	var reason *string
	err := row.Scan(&e.ID, &e.CompetitionID, &e.StageID, &e.EntrantID, &e.Source, &value, &e.OccurredAt, &e.RecordedAt, &e.ImportID, &e.ExternalRank,
		&e.RecordedBy, &e.Basis, &e.ReplacesID, &e.RevokedAt, &e.RevokedBy, &reason, &e.RevokedBasis,
		&e.RestoresID, &e.RestoreReason, &e.RequestHash, &e.ItemID, &e.Verdict, &subtasks)
	if value != nil {
		p := scoring.Points(*value)
		e.Points = &p
	}
	for _, p := range subtasks {
		e.Subtasks = append(e.Subtasks, scoring.Points(p))
	}
	if reason != nil {
		e.RevokeReason = *reason
	}
	return e, err
}

// writeErr maps the database's refusals: an actor whose account is being
// deleted, a Ticket already in an Entrant, and a file that may no longer be
// linked (the Media link guards, as in internal/news).
func writeErr(err error) error {
	if err == nil {
		return nil
	}
	if subjectlock.IsInactiveAccountReference(err) {
		return ErrForbidden
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch {
		case pg.ConstraintName == "competition_entrant_members_ticket_key":
			return ErrTicketTaken
		case pg.ConstraintName == "competition_entrant_member_same_event":
			return ErrTicketInvalid
		case pg.ConstraintName == "competition_entrants_team_name_key":
			return ErrTeamNameTaken
		case pg.ConstraintName == "competitions_slug_key":
			return ErrSlugTaken
		case pg.ConstraintName == "competition_series_slug_key":
			return ErrSeriesSlugTaken
		case pg.ConstraintName == "competition_submission_files_media_id_fkey", pg.ConstraintName == "media_attachment_purpose_fits",
			strings.HasPrefix(pg.ConstraintName, "competition_metric_keys_media_"), strings.HasPrefix(pg.ConstraintName, "competition_predictions_media_"),
			pg.Code == "23503" && strings.HasPrefix(pg.Message, "media ") && strings.HasSuffix(pg.Message, " is not current"):
			return ErrFileInvalid
		case pg.Code == "23505":
			// Another write of the same live score got in first.
			return ErrConflict
		}
	}
	return err
}

func (s *PostgresStore) Create(ctx context.Context, c Competition, first Stage, by audit.Actor) (Competition, error) {
	config := first.Config
	if len(config) == 0 {
		config = json.RawMessage(`{}`)
	}
	var out Competition
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if cancelled, err := lockEvent(ctx, tx, c.EventID); err != nil {
			return err
		} else if cancelled {
			return event.ErrCancelled
		}
		if c.SeriesID != nil {
			if err := holdSeries(ctx, tx, *c.SeriesID, nil); err != nil {
				return err
			}
		}
		created, err := scanCompetition(tx.QueryRow(ctx, `
			INSERT INTO competitions (id, event_id, name, description, entrant_mode, status, created_by, series_id, team_min, team_max)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			RETURNING `+competitionCols,
			uuid.New(), c.EventID, c.Name, c.Description, c.EntrantMode, string(c.Status), by.ID, c.SeriesID, c.TeamMin, c.TeamMax))
		if err != nil {
			return err
		}
		stage, err := scanStage(tx.QueryRow(ctx, `
			INSERT INTO competition_stages (id, competition_id, position, name, strategy, config, config_version)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING `+stageCols,
			uuid.New(), created.ID, first.Position, first.Name, first.Strategy, []byte(config), first.ConfigVersion))
		if err != nil {
			return err
		}
		created.Stages = []Stage{stage}
		out = created
		if err := audit.Record(ctx, tx, created.ID, audit.Created, by, audit.Data{}); err != nil || c.SeriesID == nil {
			return err
		}
		return audit.Record(ctx, tx, created.ID, audit.SeriesAttached, by, audit.Data{SeriesID: c.SeriesID})
	})
	if err != nil || c.SeriesID == nil {
		return out, writeErr(err)
	}
	return s.Get(ctx, out.ID)
}

// withRelated is list with each Competition's Stages, last published result
// and what it has of its Series.
func withRelated(ctx context.Context, q querier, list []Competition) ([]Competition, error) {
	if len(list) == 0 {
		return list, nil
	}
	ids := make([]uuid.UUID, len(list))
	for i, c := range list {
		ids[i] = c.ID
	}
	latest, err := latestResults(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].LatestResult = latest[list[i].ID]
	}
	if err := seriesOf(ctx, q, list); err != nil {
		return nil, err
	}
	if err := stagesOf(ctx, q, list); err != nil {
		return nil, err
	}
	return list, itemsOf(ctx, q, list)
}

func (s *PostgresStore) get(ctx context.Context, id uuid.UUID, includeArchived bool) (Competition, error) {
	q := `SELECT ` + competitionCols + ` FROM competitions WHERE id = $1`
	if !includeArchived {
		q += ` AND archived_at IS NULL`
	}
	c, err := scanCompetition(s.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Competition{}, ErrNotFound
	}
	if err != nil {
		return Competition{}, err
	}
	list, err := withRelated(ctx, s.pool, []Competition{c})
	if err != nil {
		return Competition{}, err
	}
	return list[0], nil
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (Competition, error) {
	return s.get(ctx, id, false)
}

func (s *PostgresStore) GetIncludingArchived(ctx context.Context, id uuid.UUID) (Competition, error) {
	return s.get(ctx, id, true)
}

func (s *PostgresStore) ListByEvent(ctx context.Context, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Competition, error) {
	q := `SELECT ` + competitionCols + ` FROM competitions WHERE event_id = $1`
	if condition := visibility.SQLCondition("archived_at"); condition != "" {
		q += ` AND ` + condition
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY created_at, id`, eventID)
	if err != nil {
		return nil, err
	}
	out := []Competition{}
	for rows.Next() {
		c, err := scanCompetition(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return withRelated(ctx, s.pool, out)
}

// lockCompetition reads the Competition for a change to it within tx,
// archived or not: whoever changes it at the same time waits, so the change's
// audit row says what it really changed.
//
// Whoever holds more than one of these rows takes them in this order, so no
// two wait for each other: the Event, the Competition, its Series, a judge of
// it, an Entrant, Tickets; of several Series or Tickets the lower id first. An
// account's erasure does too (lockCompetitionSubmissions in internal/user).
func lockCompetition(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Competition, error) {
	c, err := scanCompetition(tx.QueryRow(ctx, `SELECT `+competitionCols+` FROM competitions
		WHERE id = $1 FOR NO KEY UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Competition{}, ErrNotFound
	}
	return c, err
}

// lockEvent holds the Event's row, shared, within tx, before any row of its
// Competitions, and reports whether it is cancelled: its cancellation locks
// the same row, so no Competition comes to it after that. ErrNotFound when
// it is archived.
func lockEvent(ctx context.Context, tx pgx.Tx, id uuid.UUID) (cancelled bool, err error) {
	err = tx.QueryRow(ctx, `SELECT status = 'cancelled' FROM events
		WHERE id = $1 AND archived_at IS NULL FOR SHARE`, id).Scan(&cancelled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return cancelled, err
}

// lockToWrite holds the Competition's row, shared, while a write within tx
// adds to it, and checks that it still takes the write: its status is one of
// in and, with entrantID, that Entrant is active. A change of the
// Competition or of an Entrant locks the same row, so it either waits for
// the write or is seen by it.
func lockToWrite(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, in []Status, entrantID *uuid.UUID) error {
	var status Status
	err := tx.QueryRow(ctx, `SELECT status FROM competitions WHERE id = $1 AND archived_at IS NULL FOR SHARE`,
		competitionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !allowed(status, in) {
		return ErrStatus
	}
	if entrantID == nil {
		return nil
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM competition_entrants
		WHERE id = $2 AND competition_id = $1 AND status = 'active')`, competitionID, *entrantID).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrUnknownEntrant
	}
	return nil
}

func (s *PostgresStore) Update(ctx context.Context, id uuid.UUID, in UpdateInput, by audit.Actor) (Competition, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockCompetition(ctx, tx, id)
		if err != nil {
			return err
		}
		if old.ArchivedAt != nil {
			return ErrNotFound
		}
		if outdated := in.outdatesSlug(old); outdated || in.Slug != nil && *in.Slug != old.Slug {
			// A publication and a change of a Stage hold the same row, so this
			// sees them.
			var published, opened bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM competition_results WHERE competition_id = $1), `+tableOpenedSQL, id).Scan(&published, &opened); err != nil {
				return err
			}
			if published && !outdated {
				return ErrSlugFixed
			}
			if !published && !opened && outdated {
				if err := tx.QueryRow(ctx, `SELECT public.competition_new_slug($1)`, *in.Name).Scan(&in.Slug); err != nil {
					return err
				}
			}
		}
		// Whoever adds an Entrant holds the same row, shared.
		if err := in.checkEntrantSettings(old, func() (has bool, err error) {
			err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM competition_entrants WHERE competition_id = $1)`, id).Scan(&has)
			return has, err
		}); err != nil {
			return err
		}
		edited, fields := in.apply(old)
		if _, err := tx.Exec(ctx, `
			UPDATE competitions SET name = $2, description = $3, public_results = $4, slug = $5,
				entrant_mode = $6, team_min = $7, team_max = $8, updated_at = now()
			WHERE id = $1`, id, edited.Name, edited.Description, edited.PublicResults, edited.Slug,
			edited.EntrantMode, edited.TeamMin, edited.TeamMax); err != nil {
			return err
		}
		if len(fields) == 0 {
			return nil
		}
		return audit.Record(ctx, tx, id, audit.Updated, by, audit.Data{Fields: fields})
	})
	if err != nil {
		return Competition{}, writeErr(err)
	}
	return s.Get(ctx, id)
}

// closedAtSQL is a Competition's closed_at when its status becomes $2. The
// moment is this row's, not its transaction's: whatever was written while the
// change waited for the row is before it. An Event's cancellation and its
// undoing leave the moment as it was.
const closedAtSQL = `CASE WHEN $2 = 'closed' THEN clock_timestamp() END`

func (s *PostgresStore) Transition(ctx context.Context, id uuid.UUID, from []Status, to Status, reason string, by audit.Actor) (Competition, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockCompetition(ctx, tx, id)
		if err != nil {
			return err
		}
		if old.ArchivedAt != nil {
			return ErrNotFound
		}
		if !slices.Contains(from, old.Status) {
			return ErrStatus
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competitions
			SET status = $2,
				cancel_reason = CASE WHEN $2 = 'cancelled' THEN $3 ELSE cancel_reason END,
				closed_at = `+closedAtSQL+`,
				updated_at = now()
			WHERE id = $1`, id, string(to), reason); err != nil {
			return err
		}
		return audit.Record(ctx, tx, id, audit.Status, by,
			audit.Data{From: string(old.Status), To: string(to), Reason: reason})
	})
	if err != nil {
		return Competition{}, writeErr(err)
	}
	return s.Get(ctx, id)
}

func (s *PostgresStore) Archive(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockCompetition(ctx, tx, id)
		if err != nil || old.ArchivedAt != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competitions SET archived_at = now(), archived_by = $2, updated_at = now()
			WHERE id = $1`, id, by.ID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, id, audit.Archived, by, audit.Data{})
	}))
}

func (s *PostgresStore) Restore(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A Competition stays with its Event, so the Event read here is the
		// one of the row locked after it.
		var eventID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT event_id FROM competitions WHERE id = $1`, id).Scan(&eventID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		cancelled, err := lockEvent(ctx, tx, eventID)
		if err != nil {
			return err
		}
		old, err := lockCompetition(ctx, tx, id)
		if err != nil || old.ArchivedAt == nil {
			return err
		}
		// A cancelled one comes back cancelled and takes nothing.
		if cancelled && old.Status != StatusCancelled {
			return event.ErrCancelled
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competitions SET archived_at = NULL, archived_by = NULL, updated_at = now()
			WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Record(ctx, tx, id, audit.Restored, by, audit.Data{})
	}))
}

func (s *PostgresStore) History(ctx context.Context, id uuid.UUID) ([]HistoryEvent, error) {
	return s.history(ctx, "competition_id", id)
}

// history are the audit rows whose column is id, latest first.
func (s *PostgresStore) history(ctx context.Context, column string, id uuid.UUID) ([]HistoryEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.kind, a.at, a.actor_id, COALESCE(a.actor_basis, ''), a.data,
			COALESCE(u.account_state, ''), COALESCE(u.first_name, ''), COALESCE(u.last_name, ''),
			su.account_state, COALESCE(su.first_name, ''), COALESCE(su.last_name, '')
		FROM competition_audit_events a
		LEFT JOIN users u ON u.id = a.actor_id
		LEFT JOIN competition_staff st ON st.competition_id = a.competition_id AND st.id::text = a.data->>'staffId'
		LEFT JOIN competition_judges j ON j.competition_id = a.competition_id AND j.id::text = a.data->>'judgeId'
		LEFT JOIN users su ON su.id = COALESCE(st.user_id, j.user_id)
		WHERE a.`+column+` = $1
		ORDER BY a.at DESC, a.id DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistoryEvent{}
	for rows.Next() {
		var e HistoryEvent
		var data []byte
		var state, first, last, staffFirst, staffLast string
		var staffState *string
		if err := rows.Scan(&e.ID, &e.Kind, &e.At, &e.ActorID, &e.Basis, &data, &state, &first, &last,
			&staffState, &staffFirst, &staffLast); err != nil {
			return nil, err
		}
		if staffState != nil {
			e.PersonName = actorName(user.AccountState(*staffState), staffFirst, staffLast)
		}
		if err := json.Unmarshal(data, &e.Data); err != nil {
			return nil, err
		}
		e.ActorName = actorName(user.AccountState(state), first, last)
		if user.AccountState(state) != user.AccountActive {
			e.ActorID = nil
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PostgresStore) Tickets(ctx context.Context, ids []uuid.UUID) ([]TicketRef, error) {
	// Only an active Ticket becomes an Entrant (docs/ticket-cancellation.md).
	rows, err := s.pool.Query(ctx, `SELECT id, event_id, owner_id FROM tickets WHERE id = ANY($1) AND status = 'active'`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TicketRef{}
	for rows.Next() {
		var ref TicketRef
		if err := rows.Scan(&ref.ID, &ref.EventID, &ref.OwnerID); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AddIndividuals(ctx context.Context, competitionID uuid.UUID, ticketIDs []uuid.UUID, actor *uuid.UUID) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockToWrite(ctx, tx, competitionID, entrantStatuses, nil); err != nil {
			return err
		}
		// Again, with the Tickets held: one cancelled since the service
		// looked is refused, and a cancellation that comes later sees the
		// Entrant. So is one with nobody left behind it.
		tag, err := tx.Exec(ctx, `
			SELECT 1 FROM tickets t WHERE t.id = ANY($1) AND t.status = 'active' AND NOT (`+holderGoneSQL+`)
			ORDER BY t.id FOR SHARE OF t`, ticketIDs)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(ticketIDs)) {
			return ErrTicketInvalid
		}
		ids, err = insertIndividuals(ctx, tx, competitionID, ticketIDs, actor)
		return err
	})
	if err != nil {
		return nil, writeErr(err)
	}
	return ids, nil
}

// insertIndividuals writes one individual Entrant per Ticket within tx and
// returns their ids in the Tickets' order.
func insertIndividuals(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, ticketIDs []uuid.UUID, actor *uuid.UUID) ([]uuid.UUID, error) {
	if err := checkKind(ctx, tx, competitionID, KindIndividual); err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(ticketIDs))
	batch := &pgx.Batch{}
	for i, tid := range ticketIDs {
		ids[i] = uuid.New()
		// clock_timestamp keeps the Tickets' order among Entrants written in
		// one transaction.
		batch.Queue(`INSERT INTO competition_entrants (id, competition_id, kind, created_by, created_at, updated_at)
			VALUES ($1, $2, 'individual', $3, clock_timestamp(), clock_timestamp())`, ids[i], competitionID, actor)
		batch.Queue(`INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id)
			VALUES ($1, $2, $3)`, ids[i], competitionID, tid)
	}
	return ids, tx.SendBatch(ctx, batch).Close()
}

// writtenAt is the moment a ledger write within tx has: what it adds is
// recorded then and what it takes back is revoked then. It is read once the
// Competition's row is held, in a statement of its own: now() is when the
// transaction began, which is before the wait for that row, and would put the
// write before a freeze or a closing that it came after (Past.at).
func writtenAt(ctx context.Context, tx pgx.Tx) (at time.Time, err error) {
	err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at)
	return at, err
}

// querier is the pool, or a transaction that reads what it is about to
// change.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *PostgresStore) SetEntrantStatus(ctx context.Context, in EntrantStatusChange) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := lockCompetition(ctx, tx, in.CompetitionID)
		if err != nil {
			return err
		}
		if c.ArchivedAt != nil {
			return ErrNotFound
		}
		if !allowed(c.Status, scoreStatuses) {
			return ErrStatus
		}
		var from string
		err = tx.QueryRow(ctx, `SELECT status FROM competition_entrants WHERE id = $2 AND competition_id = $1 FOR NO KEY UPDATE`,
			in.CompetitionID, in.EntrantID).Scan(&from)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !slices.Contains(in.From, from) {
			return ErrEntrantStatus
		}
		if in.To == EntrantActive {
			// Its Ticket may have been cancelled while it was out; one being
			// cancelled now holds the Ticket's row.
			rows, err := tx.Query(ctx, `
				SELECT t.status = 'active' FROM tickets t
				JOIN competition_entrant_members m ON m.ticket_id = t.id
				WHERE m.entrant_id = $1
				ORDER BY t.id
				FOR SHARE OF t`, in.EntrantID)
			if err != nil {
				return err
			}
			active, err := pgx.CollectRows(rows, pgx.RowTo[bool])
			if err != nil {
				return err
			}
			// A team whose last member left while it was out.
			if len(active) == 0 {
				return ErrTeamEmpty
			}
			if slices.Contains(active, false) {
				return ErrEntrantTicket
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_entrants SET status = $2, status_reason = $3, status_changed_at = clock_timestamp(),
				status_changed_by = $4, status_basis = NULLIF($5, ''), updated_at = clock_timestamp()
			WHERE id = $1`, in.EntrantID, in.To, in.Reason, in.By.ID, in.By.Basis); err != nil {
			return err
		}
		return audit.Record(ctx, tx, in.CompetitionID, audit.EntrantStatus, in.By,
			audit.Data{EntrantID: &in.EntrantID, From: from, To: in.To, Reason: in.Reason})
	}))
}

func (s *PostgresStore) Entrants(ctx context.Context, competitionID uuid.UUID) ([]Entrant, error) {
	return queryEntrants(ctx, s.pool, competitionID)
}

func queryEntrants(ctx context.Context, q querier, competitionID uuid.UUID) ([]Entrant, error) {
	rows, err := q.Query(ctx, `
		SELECT e.id, e.competition_id, e.kind, e.team_name, e.status, e.status_reason, e.created_at, e.opened_by_member, CASE WHEN NOT e.opened_by_member THEN e.created_by END,
			e.status_changed_at, e.status_changed_by, COALESCE(e.status_basis, ''), e.name_hidden,
			m.ticket_id, t.ticket_type, u.account_state, COALESCE(u.first_name, ''), COALESCE(u.last_name, ''),
			t.guest_first_name, t.guest_last_name, t.owner_id,
			EXISTS (SELECT 1 FROM competition_hidden_members h
				WHERE h.competition_id = e.competition_id AND h.ticket_id = m.ticket_id)
		FROM competition_entrants e
		LEFT JOIN competition_entrant_members m ON m.entrant_id = e.id
		LEFT JOIN tickets t ON t.id = m.ticket_id
		LEFT JOIN users u ON u.id = t.owner_id
		WHERE e.competition_id = $1
		ORDER BY e.created_at, e.id, m.created_at, m.ticket_id`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entrant{}
	for rows.Next() {
		var e Entrant
		var ticketID *uuid.UUID
		var ticketType, guestFirst, guestLast *string
		var state *string
		var first, last string
		var owner *uuid.UUID
		var hidden bool
		if err := rows.Scan(&e.ID, &e.CompetitionID, &e.Kind, &e.TeamName, &e.Status, &e.StatusReason, &e.CreatedAt, &e.OpenedByMember, &e.addedBy,
			&e.StatusChangedAt, &e.StatusChangedBy, &e.StatusBasis, &e.NameHidden,
			&ticketID, &ticketType, &state, &first, &last, &guestFirst, &guestLast, &owner, &hidden); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].ID != e.ID {
			e.Members = []Member{}
			out = append(out, e)
		}
		if ticketID == nil || ticketType == nil {
			continue
		}
		var accountState user.AccountState
		if state != nil {
			accountState = user.AccountState(*state)
		}
		cur := &out[len(out)-1]
		cur.Members = append(cur.Members, Member{
			TicketID: *ticketID, TicketType: *ticketType,
			DisplayName: memberName(*ticketType, accountState, first, last, deref(guestFirst), deref(guestLast)),
			OwnerID:     owner, NameHidden: hidden,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].DisplayName = entrantName(out[i])
	}
	hidden, err := hiddenInSeries(ctx, q, competitionID)
	if err != nil {
		return nil, err
	}
	hidden.markEntrants(out)
	return out, nil
}

func (s *PostgresStore) Candidates(ctx context.Context, competitionID, eventID uuid.UUID) ([]Candidate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.ticket_type, u.account_state, COALESCE(u.first_name, ''), COALESCE(u.last_name, ''),
			t.guest_first_name, t.guest_last_name,
			`+cameSQL+`,
			EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.ticket_id = t.id AND m.competition_id = $2)
		FROM tickets t
		JOIN events e ON e.id = t.event_id
		LEFT JOIN users u ON u.id = t.owner_id
		WHERE t.event_id = $1 AND t.status = 'active' AND NOT (`+holderGoneSQL+`)
		ORDER BY t.created_at, t.id`, eventID, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Candidate{}
	for rows.Next() {
		var c Candidate
		var state *string
		var first, last string
		var guestFirst, guestLast *string
		if err := rows.Scan(&c.TicketID, &c.TicketType, &state, &first, &last, &guestFirst, &guestLast, &c.CheckedIn, &c.Entrant); err != nil {
			return nil, err
		}
		var accountState user.AccountState
		if state != nil {
			accountState = user.AccountState(*state)
		}
		c.DisplayName = memberName(c.TicketType, accountState, first, last, deref(guestFirst), deref(guestLast))
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListByTicketOwner(ctx context.Context, owner uuid.UUID) ([]MyCompetition, error) {
	rows, err := s.pool.Query(ctx, `
		WITH own AS MATERIALIZED (SELECT id FROM tickets WHERE owner_id = $1 AND status = 'active')
		SELECT c.id, c.name, c.status, ev.id, ev.name, ev.start_date, ev.end_date,
			e.id, e.kind, NULLIF(e.team_name, ''), e.created_at,
			w.rank, w.score, r.version, r.published_at,
			(SELECT count(*) FROM competition_result_rows n WHERE n.result_id = r.id)
		FROM competition_entrants e
		JOIN competitions c ON c.id = e.competition_id
		JOIN events ev ON ev.id = c.event_id
		LEFT JOIN LATERAL (
			SELECT v.id, v.version, v.published_at FROM competition_results v
			WHERE v.competition_id = c.id AND c.status <> 'cancelled'
			ORDER BY v.version DESC LIMIT 1) r ON true
		LEFT JOIN competition_result_rows w ON w.result_id = r.id AND w.entrant_id = e.id
			AND (e.kind <> 'team' OR EXISTS (SELECT 1 FROM competition_result_members p JOIN own ON own.id = p.ticket_id
				WHERE p.result_id = r.id AND p.entrant_id = e.id))
		WHERE e.status = 'active'
		  -- Whose team is published is in that team, wherever they went since.
		  AND e.id IN (
			SELECT p.entrant_id FROM competition_result_members p JOIN own ON own.id = p.ticket_id
			WHERE p.result_id = r.id
			UNION ALL
			SELECT m.entrant_id FROM competition_entrant_members m JOIN own ON own.id = m.ticket_id
			WHERE m.competition_id = c.id AND NOT EXISTS (
				SELECT 1 FROM competition_result_members p JOIN competition_entrants pe ON pe.id = p.entrant_id
				WHERE p.result_id = r.id AND p.ticket_id = m.ticket_id AND pe.status = 'active'))
		  -- The few rows that can be theirs, by Ticket.
		  AND e.id IN (
			SELECT entrant_id FROM competition_entrant_members WHERE ticket_id IN (SELECT id FROM own)
			UNION ALL
			SELECT entrant_id FROM competition_result_members WHERE ticket_id IN (SELECT id FROM own))
		  AND c.status <> 'draft' AND c.archived_at IS NULL
		  AND c.status_before_event_cancel IS DISTINCT FROM 'draft'
		  AND ev.status <> 'draft' AND ev.archived_at IS NULL
		ORDER BY ev.start_date DESC NULLS LAST, c.created_at DESC, c.id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MyCompetition{}
	for rows.Next() {
		var m MyCompetition
		var rank, version *int
		var score *int64
		var publishedAt *time.Time
		var entrants int
		if err := rows.Scan(&m.Competition.ID, &m.Competition.Name, &m.Competition.Status,
			&m.Event.ID, &m.Event.Name, &m.Event.StartDate, &m.Event.EndDate,
			&m.Entrant.ID, &m.Entrant.Kind, &m.Entrant.TeamName, &m.Entrant.EnteredAt,
			&rank, &score, &version, &publishedAt, &entrants); err != nil {
			return nil, err
		}
		if rank != nil {
			m.Result = &MyResult{Rank: *rank, Score: scoring.Points(*score).String(), Points: scoring.Points(*score),
				Entrants: entrants, Version: *version, PublishedAt: *publishedAt}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (s *PostgresStore) SetManualScore(ctx context.Context, in ManualScore) (Entry, error) {
	var out Entry
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockToWrite(ctx, tx, in.CompetitionID, scoreStatuses, &in.EntrantID); err != nil {
			return err
		}
		stage, err := takesScores(ctx, tx, in.StageID)
		if err != nil {
			return err
		}
		if !stage.has(in.EntrantID) {
			return ErrNotInStage
		}
		live, err := scanEntry(tx.QueryRow(ctx, `
			SELECT `+entryCols+` FROM competition_submissions
			WHERE stage_id = $1 AND entrant_id = $2 AND source <> 'native' AND item_id IS NULL AND revoked_at IS NULL
			FOR UPDATE`, in.StageID, in.EntrantID))
		hasLive := true
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			hasLive = false
		case err != nil:
			return err
		}
		if err := checkLive(in, hasLive, func() *Entry { return &live }); err != nil {
			return err
		}
		// Only now: whoever writes a score holds the Competition's row shared,
		// so the live one may have been written while this waited for it, or
		// just before. An earlier moment would have two scores live at once.
		at, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		var replaces *uuid.UUID
		if hasLive {
			if _, err := tx.Exec(ctx, `
				UPDATE competition_submissions SET revoked_at = $5, revoked_by = $2, revoke_reason = $3,
					revoked_basis = NULLIF($4, '')
				WHERE id = $1`, live.ID, in.Actor, in.Reason, in.Basis, at); err != nil {
				return err
			}
			replaces = &live.ID
		}
		out, err = scanEntry(tx.QueryRow(ctx, `
			INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value, recorded_by, replaces_id, actor_basis,
				restores_id, restore_reason, external_rank, occurred_at, recorded_at)
			VALUES ($1, $2, $3, $4, 'manual', $5, $6, $7, NULLIF($8, ''), $9::uuid, CASE WHEN $9::uuid IS NULL THEN NULL ELSE $10 END, $11, $12, $12)
			RETURNING `+entryCols,
			uuid.New(), in.CompetitionID, in.StageID, in.EntrantID, int64(in.Points), in.Actor, replaces, in.Basis, in.RestoresID, in.Reason, in.ExternalRank, at))
		return err
	})
	if isLiveScoreRace(err) {
		// Another write's score became live after this one looked: the
		// caller has not seen it.
		return Entry{}, s.scoreChanged(ctx, in)
	}
	if err != nil {
		return Entry{}, writeErr(err)
	}
	return out, nil
}

func isLiveScoreRace(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" &&
		(pg.ConstraintName == "competition_submissions_live_manual_idx" || pg.ConstraintName == "competition_submissions_replaces_idx")
}

// scoreChanged is ScoreChangedError with the live score as it is now.
func (s *PostgresStore) scoreChanged(ctx context.Context, in ManualScore) error {
	live, err := scanEntry(s.pool.QueryRow(ctx, `
		SELECT `+entryCols+` FROM competition_submissions
		WHERE stage_id = $1 AND entrant_id = $2 AND source <> 'native' AND item_id IS NULL AND revoked_at IS NULL`, in.StageID, in.EntrantID))
	if err != nil {
		return &ScoreChangedError{}
	}
	return &ScoreChangedError{Current: &live}
}

func (s *PostgresStore) Revoke(ctx context.Context, competitionID, entryID uuid.UUID, actor *uuid.UUID, basis, reason string) (Entry, error) {
	var out Entry
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockToWrite(ctx, tx, competitionID, scoreStatuses, nil); err != nil {
			return err
		}
		at, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanEntry(tx.QueryRow(ctx, `
			UPDATE competition_submissions SET revoked_at = $6, revoked_by = $3, revoke_reason = $4,
				revoked_basis = NULLIF($5, '')
			WHERE id = $2 AND competition_id = $1 AND revoked_at IS NULL
			RETURNING `+entryCols, competitionID, entryID, actor, reason, basis, at))
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM competition_submissions WHERE id = $2 AND competition_id = $1)`,
			competitionID, entryID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrConflict
		}
		return ErrNotFound
	})
	if err != nil {
		return Entry{}, writeErr(err)
	}
	return out, nil
}

func (s *PostgresStore) Entries(ctx context.Context, competitionID uuid.UUID) ([]Entry, error) {
	return queryEntries(ctx, s.pool, competitionID)
}

func queryEntries(ctx context.Context, q querier, competitionID uuid.UUID) ([]Entry, error) {
	rows, err := q.Query(ctx, `SELECT `+entryCols+` FROM competition_submissions
		WHERE competition_id = $1 ORDER BY recorded_at, id`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
