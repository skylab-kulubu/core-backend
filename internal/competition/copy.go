package competition

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// copySourceCols are what a copy takes from its source Competition.
const copySourceCols = `id, event_id, name, description, entrant_mode, team_min, team_max, public_results, composite`

func scanCopySource(row pgx.CollectableRow) (Competition, error) {
	var c Competition
	err := row.Scan(&c.ID, &c.EventID, &c.Name, &c.Description, &c.EntrantMode, &c.TeamMin, &c.TeamMax, &c.PublicResults, &c.Composite)
	return c, err
}

// CopyForEvent copies the source Event's current Competitions and their
// stages into the copy Event, inside the caller's transaction (event copy),
// each as CopyOne does, with its own name. by is who copies, off the strategies
// that are off.
func CopyForEvent(off ...string) event.CompetitionCopier {
	return func(ctx context.Context, tx pgx.Tx, source, copy uuid.UUID, shift func(time.Time) time.Time, by *uuid.UUID) error {
		rows, err := tx.Query(ctx, `
			SELECT `+copySourceCols+` FROM competitions
			WHERE event_id = $1 AND archived_at IS NULL
			ORDER BY created_at, id`, source)
		if err != nil {
			return err
		}
		competitions, err := pgx.CollectRows(rows, scanCopySource)
		if err != nil {
			return err
		}
		for _, c := range competitions {
			if err := writeCopy(ctx, tx, c, uuid.New(), copy, shift, audit.Actor{ID: by}, off); err != nil {
				return err
			}
		}
		return nil
	}
}

// CopyOne copies the source Competition into the Event as the Competition
// id, inside the caller's transaction: ErrNotFound when the source is not
// there or archived. The copy starts as a draft with the source's
// description, entrant mode, team limits and whether its results are public,
// and its name unless name gives another; each stage keeps its position, name, strategy,
// config, config version and who sees its table, its dates moved by shift
// (nil: the copy's stages have no dates, and a table that would freeze is
// hidden), and its Items but the archived ones. A Stage scored by one of off,
// the strategies that are off, is scored by hand in the copy. How the result
// is made of several stages, their weights included, is copied too; archived
// stages and a Stage's answer key are not, nor the flags and hints of its tasks.
// Entrants and their members, who advanced, submissions, adjustments, published
// results and the cancel reason are not copied. by is who copies:
// the copy's creator when they have an account row, and the actor of its
// lifecycle record's first row, which names the source.
func CopyOne(ctx context.Context, tx pgx.Tx, source, id, eventID uuid.UUID, name *string, shift func(time.Time) time.Time, by audit.Actor, off []string) error {
	rows, err := tx.Query(ctx, `
		SELECT `+copySourceCols+` FROM competitions
		WHERE id = $1 AND archived_at IS NULL FOR SHARE`, source)
	if err != nil {
		return err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanCopySource)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if name != nil {
		c.Name = *name
	}
	return writeCopy(ctx, tx, c, id, eventID, shift, by, off)
}

// writeCopy writes source's copy, with source's name, its stages and their
// Items.
func writeCopy(ctx context.Context, tx pgx.Tx, source Competition, id, eventID uuid.UUID, shift func(time.Time) time.Time, by audit.Actor, off []string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO competitions (id, event_id, name, description, entrant_mode, team_min, team_max, status, public_results, created_by, composite)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'draft', $8, (SELECT id FROM users WHERE id = $9), $10)`,
		id, eventID, source.Name, source.Description, source.EntrantMode, source.TeamMin, source.TeamMax, source.PublicResults, by.ID, source.Composite); err != nil {
		return err
	}
	if err := audit.Record(ctx, tx, id, audit.CopiedFrom, by,
		audit.Data{CompetitionID: &source.ID, EventID: &source.EventID}); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT id, row_number() OVER (ORDER BY position), name, strategy, config, config_version, starts_at, ends_at, visibility, freeze_at, weight
		FROM competition_stages WHERE competition_id = $1 AND archived_at IS NULL ORDER BY position`, source.ID)
	if err != nil {
		return err
	}
	stages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Stage, error) {
		var st Stage
		err := row.Scan(&st.ID, &st.Position, &st.Name, &st.Strategy, &st.Config, &st.ConfigVersion, &st.StartsAt, &st.EndsAt, &st.Visibility, &st.FreezeAt, &st.Weight)
		return st, err
	})
	if err != nil {
		return err
	}
	for _, st := range stages {
		copiedStage := uuid.New()
		visibility, freezeAt := copiedVisibility(st, shift)
		byHand := slices.Contains(off, st.Strategy)
		if byHand {
			st.Strategy, st.Config = scoring.SourceManual, configOf(nil)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_stages (id, competition_id, position, name, strategy, config, config_version, starts_at, ends_at, visibility, freeze_at, weight)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			copiedStage, id, st.Position, st.Name, st.Strategy, []byte(st.Config), st.ConfigVersion,
			moved(st.StartsAt, shift), moved(st.EndsAt, shift), visibility, freezeAt, st.Weight); err != nil {
			return err
		}
		if byHand {
			continue
		}
		if err := copyItems(ctx, tx, st.ID, copiedStage); err != nil {
			return err
		}
	}
	return nil
}

// copiedVisibility is who sees the table of st's copy, and when it freezes: a
// frozen one without a moment is hidden, never live.
func copiedVisibility(st Stage, shift func(time.Time) time.Time) (string, *time.Time) {
	freezeAt := moved(st.FreezeAt, shift)
	if st.Visibility == VisibilityFrozen && freezeAt == nil {
		return VisibilityHidden, nil
	}
	return st.Visibility, freezeAt
}

func moved(t *time.Time, shift func(time.Time) time.Time) *time.Time {
	if t == nil || shift == nil {
		return nil
	}
	m := shift(*t)
	return &m
}

// stageShift is how a copy's stage dates move from the source's Event to the
// target's: by the distance between their starts, as an Event copy's
// (event.Shift); nil when either has no start.
func stageShift(source, target *time.Time) func(time.Time) time.Time {
	if source == nil || target == nil {
		return nil
	}
	return event.NewShift(source, *target).Time
}

func (s *PostgresStore) Copy(ctx context.Context, w CopyWrite) (Competition, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Both Events before the source Competition, the order an Event's
		// cancellation locks in: neither is archived, moved to another date
		// or, the target, cancelled while the copy is written.
		rows, err := tx.Query(ctx, `
			SELECT id, start_date, status = 'cancelled' FROM events
			WHERE archived_at IS NULL
				AND id IN ($1, (SELECT event_id FROM competitions WHERE id = $2))
			ORDER BY id FOR SHARE`, w.EventID, w.SourceID)
		if err != nil {
			return err
		}
		type lockedEvent struct {
			start     *time.Time
			cancelled bool
		}
		events := map[uuid.UUID]lockedEvent{}
		var id uuid.UUID
		var locked lockedEvent
		if _, err := pgx.ForEachRow(rows, []any{&id, &locked.start, &locked.cancelled}, func() error {
			events[id] = locked
			return nil
		}); err != nil {
			return err
		}
		target, ok := events[w.EventID]
		if !ok {
			return ErrNotFound
		}
		if target.cancelled {
			return event.ErrCancelled
		}
		// The Competition stays with its Event, so its id is the locked one's.
		var sourceEvent uuid.UUID
		err = tx.QueryRow(ctx, `SELECT event_id FROM competitions WHERE id = $1`, w.SourceID).Scan(&sourceEvent)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		source, ok := events[sourceEvent]
		if !ok {
			return ErrNotFound
		}
		return CopyOne(ctx, tx, w.SourceID, w.ID, w.EventID, w.Name, stageShift(source.start, target.start), w.By, w.Off)
	})
	if err != nil {
		return Competition{}, writeErr(err)
	}
	return s.Get(ctx, w.ID)
}

func (s *MemoryStore) Copy(ctx context.Context, w CopyWrite) (Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, err := s.get(w.SourceID, false)
	if err != nil {
		return Competition{}, err
	}
	target, err := s.liveEvent(ctx, w.EventID)
	if err != nil {
		return Competition{}, err
	}
	if target.Status == event.StatusCancelled {
		return Competition{}, event.ErrCancelled
	}
	from, err := s.liveEvent(ctx, source.EventID)
	if err != nil {
		return Competition{}, err
	}
	if _, taken := s.competitions[w.ID]; taken {
		return Competition{}, ErrConflict
	}
	now := time.Now().UTC()
	copied := Competition{
		ID: w.ID, EventID: w.EventID, Name: source.Name, Description: source.Description,
		EntrantMode: source.EntrantMode, TeamMin: source.TeamMin, TeamMax: source.TeamMax, Status: StatusDraft, PublicResults: source.PublicResults,
		CreatedBy: w.By.ID, CreatedAt: now, UpdatedAt: now, Stages: []Stage{}, Composite: s.competitions[w.SourceID].Composite,
	}
	if w.Name != nil {
		copied.Name = *w.Name
	}
	copied.Slug = newSlug(copied.Name)
	shift := stageShift(from.StartDate, target.StartDate)
	for _, st := range source.Stages {
		st.ID, st.CompetitionID = uuid.New(), w.ID
		st.StartsAt, st.EndsAt = moved(st.StartsAt, shift), moved(st.EndsAt, shift)
		st.Visibility, st.FreezeAt = copiedVisibility(st, shift)
		st.CreatedAt, st.UpdatedAt = now, now
		st.items, st.advanced, st.into = copiedItems(st, now), nil, nil
		if slices.Contains(w.Off, st.Strategy) {
			st.Strategy, st.Config, st.items = scoring.SourceManual, configOf(nil), nil
		}
		copied.Stages = append(copied.Stages, st)
	}
	s.competitions[w.ID] = copied
	s.record(w.ID, audit.CopiedFrom, w.By, audit.Data{CompetitionID: &source.ID, EventID: &source.EventID})
	return s.withSeries(copied), nil
}

// copiedItems are copyItems' of the copied Stage st, which has the source's.
func copiedItems(st Stage, now time.Time) []Item {
	var out []Item
	for _, i := range st.items {
		if i.ArchivedAt != nil {
			continue
		}
		i.ID, i.StageID, i.Position = uuid.New(), st.ID, len(out)+1
		i.CreatedAt, i.UpdatedAt = now, now
		out = append(out, i)
	}
	return out
}

// liveEvent is an Event a write reads: ErrNotFound when it is archived.
func (s *MemoryStore) liveEvent(ctx context.Context, id uuid.UUID) (event.Event, error) {
	ev, err := s.events.Get(ctx, id)
	if errors.Is(err, event.ErrNotFound) {
		return event.Event{}, ErrNotFound
	}
	return ev, err
}
