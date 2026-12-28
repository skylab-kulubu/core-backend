package competition

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// PostgresFlags is the FlagStore.
type PostgresFlags struct {
	pool *pgxpool.Pool
	key  *FlagKey
}

func NewPostgresFlags(pool *pgxpool.Pool, key *FlagKey) *PostgresFlags {
	return &PostgresFlags{pool: pool, key: key}
}

// liveItem is the Stage's Item that counts, ErrItemNotFound for any other.
func (st Stage) liveItem(id uuid.UUID) (Item, error) {
	at := itemIndex(st.items, id)
	if at < 0 || st.items[at].ArchivedAt != nil {
		return Item{}, ErrItemNotFound
	}
	return st.items[at], nil
}

// itemIDs are the Stage's live Items.
func (st Stage) itemIDs() []uuid.UUID {
	ids := []uuid.UUID{}
	for _, item := range st.liveItems() {
		ids = append(ids, item.ID)
	}
	return ids
}

// queryFlags are the flags of the Items, each one's in order.
func queryFlags(ctx context.Context, q querier, items ...uuid.UUID) (map[uuid.UUID][]lockedFlag, error) {
	rows, err := q.Query(ctx, `
		SELECT item_id, kind, case_insensitive, key_id, secret FROM competition_item_secrets
		WHERE item_id = ANY($1) ORDER BY item_id, position`, items)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]lockedFlag{}
	var id uuid.UUID
	var f lockedFlag
	_, err = pgx.ForEachRow(rows, []any{&id, &f.kind, &f.caseInsensitive, &f.keyID, &f.secret}, func() error {
		f.keyID, f.secret = slices.Clone(f.keyID), slices.Clone(f.secret)
		out[id] = append(out[id], f)
		return nil
	})
	return out, err
}

// queryHints are the hints of the Items, each one's in order.
func queryHints(ctx context.Context, q querier, items ...uuid.UUID) (map[uuid.UUID][]TaskHint, error) {
	rows, err := q.Query(ctx, `
		SELECT h.item_id, h.id, h.cost, h.body, (SELECT count(*) FROM competition_hint_openings o WHERE o.hint_id = h.id)
		FROM competition_item_hints h WHERE h.item_id = ANY($1) ORDER BY h.item_id, h.position, h.id`, items)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]TaskHint{}
	var id uuid.UUID
	var h TaskHint
	_, err = pgx.ForEachRow(rows, []any{&id, &h.ID, &h.Cost, &h.Text, &h.OpenedBy}, func() error {
		out[id] = append(out[id], h)
		return nil
	})
	return out, err
}

func (s *PostgresFlags) Tasks(ctx context.Context, competitionID, stageID uuid.UUID) ([]Task, error) {
	st, err := queryStage(ctx, s.pool, competitionID, stageID)
	if err != nil {
		return nil, err
	}
	if !st.flagged() {
		return nil, ErrNotFlagged
	}
	flags, err := queryFlags(ctx, s.pool, st.itemIDs()...)
	if err != nil {
		return nil, err
	}
	hints, err := queryHints(ctx, s.pool, st.itemIDs()...)
	if err != nil {
		return nil, err
	}
	out := []Task{}
	for _, id := range st.itemIDs() {
		task := Task{ItemID: id, Ready: s.key.locked(flags[id]), Flags: []TaskFlag{}, Hints: append([]TaskHint{}, hints[id]...)}
		for _, f := range flags[id] {
			task.Flags = append(task.Flags, TaskFlag{Type: f.kind, CaseInsensitive: f.caseInsensitive})
		}
		out = append(out, task)
	}
	return out, nil
}

// change writes to a task under the Competition's row, which a flag that is
// being tried holds shared, and to the lifecycle record that field of it
// changed.
func (s *PostgresFlags) change(ctx context.Context, w TaskWrite, field string, write func(tx pgx.Tx) error) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockSubmissions(ctx, tx, w.CompetitionID, w.By); err != nil {
			return err
		}
		st, err := queryStage(ctx, tx, w.CompetitionID, w.StageID)
		if err != nil {
			return err
		}
		if !st.flagged() {
			return ErrNotFlagged
		}
		if _, err := st.liveItem(w.ItemID); err != nil {
			return err
		}
		if err := write(tx); err != nil {
			return err
		}
		return audit.Record(ctx, tx, w.CompetitionID, audit.Updated, w.By, audit.Data{StageID: &w.StageID, ItemID: &w.ItemID, Fields: []string{field}})
	}))
}

func (s *PostgresFlags) SetFlags(ctx context.Context, w TaskWrite, flags []Flag) error {
	return s.change(ctx, w, "items.flags", func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(`DELETE FROM competition_item_secrets WHERE item_id = $1`, w.ItemID)
		for i, f := range flags {
			locked := s.key.lock(w.ItemID, f)
			batch.Queue(`INSERT INTO competition_item_secrets (id, item_id, position, kind, case_insensitive, key_id, secret) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				uuid.New(), w.ItemID, i+1, locked.kind, locked.caseInsensitive, locked.keyID, locked.secret)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

func (s *PostgresFlags) SetHints(ctx context.Context, w TaskWrite, hints []Hint) error {
	return s.change(ctx, w, "items.hints", func(tx pgx.Tx) error {
		all, err := queryHints(ctx, tx, w.ItemID)
		if err != nil {
			return err
		}
		old, kept := all[w.ItemID], []uuid.UUID{}
		at := func(id uuid.UUID) int { return slices.IndexFunc(old, func(h TaskHint) bool { return h.ID == id }) }
		batch := &pgx.Batch{}
		for i, h := range hints {
			if h.ID == nil {
				h.ID = new(uuid.New())
			} else if was := at(*h.ID); was < 0 {
				return ErrHintNotFound
			} else if old[was].OpenedBy > 0 && (old[was].Cost != h.Cost || old[was].Text != h.Text) {
				return ErrHintOpened
			}
			kept = append(kept, *h.ID)
			batch.Queue(`
				INSERT INTO competition_item_hints (id, item_id, position, cost, body) VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (id) DO UPDATE SET position = $3, cost = $4, body = $5, updated_at = clock_timestamp()`,
				*h.ID, w.ItemID, i+1, h.Cost, h.Text)
		}
		for _, h := range old {
			if slices.Contains(kept, h.ID) {
				continue
			}
			if h.OpenedBy > 0 {
				return ErrHintOpened
			}
			batch.Queue(`DELETE FROM competition_item_hints WHERE id = $1`, h.ID)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

func (s *PostgresFlags) Attempts(ctx context.Context, competitionID, stageID, entrantID uuid.UUID) (out EntrantAttempts, err error) {
	st, err := queryStage(ctx, s.pool, competitionID, stageID)
	if err != nil {
		return out, err
	}
	wrong, err := queryWrong(ctx, s.pool, st, entrantID)
	if err != nil {
		return out, err
	}
	out.Wrong = []WrongFlags{}
	for _, item := range st.items {
		if n := wrong[item.ID]; n > 0 {
			out.Wrong = append(out.Wrong, WrongFlags{ItemID: item.ID, Wrong: n})
		}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, item_id, submitted_at, correct FROM competition_flag_attempts
		WHERE competition_id = $1 AND stage_id = $2 AND entrant_id = $3 ORDER BY submitted_at DESC, id`, competitionID, stageID, entrantID)
	if err != nil {
		return out, err
	}
	out.Attempts, err = pgx.AppendRows([]FlagAttempt{}, rows, pgx.RowToStructByPos[FlagAttempt])
	return out, err
}

// queryWrong is how many wrong flags the Entrant tried on each of the Stage's
// Items.
func queryWrong(ctx context.Context, q querier, st Stage, entrantID uuid.UUID) (map[uuid.UUID]int, error) {
	rows, err := q.Query(ctx, `
		SELECT w.item_id, w.wrong FROM competition_flag_counts w JOIN competition_items i ON i.id = w.item_id
		WHERE i.stage_id = $1 AND w.entrant_id = $2`, st.ID, entrantID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]int{}
	var id uuid.UUID
	var wrong int
	_, err = pgx.ForEachRow(rows, []any{&id, &wrong}, func() error {
		out[id] = wrong
		return nil
	})
	return out, err
}

// querySolved is when the Entrant solved each of the Stage's Items.
func querySolved(ctx context.Context, q querier, st Stage, entrantID uuid.UUID) (map[uuid.UUID]time.Time, error) {
	rows, err := q.Query(ctx, `
		SELECT item_id, min(occurred_at) FROM competition_submissions
		WHERE stage_id = $1 AND entrant_id = $2 AND verdict = 'accepted' AND revoked_at IS NULL GROUP BY item_id`, st.ID, entrantID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]time.Time{}
	var id uuid.UUID
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&id, &at}, func() error {
		out[id] = at
		return nil
	})
	return out, err
}

// queryOpened are the hints the Entrant opened.
func queryOpened(ctx context.Context, q querier, entrantID uuid.UUID) (map[uuid.UUID]bool, error) {
	rows, err := q.Query(ctx, `SELECT hint_id FROM competition_hint_openings WHERE entrant_id = $1`, entrantID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]bool{}
	var id uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
		out[id] = true
		return nil
	})
	return out, err
}

// querySolves is how many Entrants had solved each of the Stage's Items at that
// moment, as its table then has them (Past.at): the active ones in the Stage, by
// what was written and not taken back yet, on the Items it had. The table itself
// needs the whole ledger, and every look at the tasks asks this.
func querySolves(ctx context.Context, q querier, competitionID uuid.UUID, st Stage, at time.Time) (map[uuid.UUID]int, error) {
	var items []byte
	err := q.QueryRow(ctx, `
		SELECT strategy, items FROM competition_stage_past_settings
		WHERE stage_id = $1 AND replaced_at > $2 ORDER BY replaced_at, config_version LIMIT 1`, st.ID, at).Scan(&st.Strategy, &items)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		st.items = nil
		if err := json.Unmarshal(items, &st.items); err != nil {
			return nil, err
		}
	}
	out := map[uuid.UUID]int{}
	if !st.takesVerdicts() {
		return out, nil
	}
	ids := []uuid.UUID{}
	for _, item := range st.liveItems() {
		ids = append(ids, item.ID)
	}
	rows, err := q.Query(ctx, `
		WITH shown AS MATERIALIZED (
			SELECT e.id FROM competition_entrants e
			WHERE e.competition_id = $1 AND e.created_at <= $3
			  AND COALESCE((SELECT a.data->>'from' FROM competition_audit_events a
				WHERE a.competition_id = $1 AND a.kind = $4 AND a.at > $3 AND a.data->>'entrantId' = e.id::text
				ORDER BY a.at, a.id LIMIT 1), e.status) = 'active'
			  AND ($5 OR EXISTS (SELECT 1 FROM competition_advancements v
				JOIN competition_advancement_entrants x ON x.advancement_id = v.id AND x.entrant_id = e.id
				WHERE v.to_stage_id = $2 AND v.recorded_at <= $3 AND (v.revoked_at IS NULL OR v.revoked_at > $3)))
		)
		SELECT s.item_id, count(DISTINCT s.entrant_id) FROM competition_submissions s JOIN shown ON shown.id = s.entrant_id
		WHERE s.stage_id = $2 AND s.item_id = ANY($6) AND s.verdict = 'accepted'
		  AND s.recorded_at <= $3 AND s.occurred_at <= $3 AND (s.revoked_at IS NULL OR s.revoked_at > $3)
		GROUP BY s.item_id`, competitionID, st.ID, at, string(audit.EntrantStatus), st.Position <= 1, ids)
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	var solves int
	_, err = pgx.ForEachRow(rows, []any{&id, &solves}, func() error {
		out[id] = solves
		return nil
	})
	return out, err
}

// queryWorth is what the Stage's tasks give now, but for those whose value says
// how many solved them while the Entrants may not see that: the table is hidden
// from them, another Stage's is shown, or a result is published. public is
// whether the public pages, where they see it, are on. A frozen table's tasks
// give what they did then.
func queryWorth(ctx context.Context, q querier, competitionID uuid.UUID, st Stage, tasks map[uuid.UUID]scoring.Task, public bool, now time.Time) (map[uuid.UUID]scoring.Points, error) {
	out, dynamic := map[uuid.UUID]scoring.Points{}, false
	for id, task := range tasks {
		if task.Dynamic() {
			dynamic = true
		} else {
			out[id] = task.Worth(0)
		}
	}
	if !dynamic || !public {
		return out, nil
	}
	c, err := scanCompetition(q.QueryRow(ctx, `SELECT `+competitionCols+` FROM competitions WHERE id = $1`, competitionID))
	if err != nil {
		return nil, err
	}
	list, err := withRelated(ctx, q, []Competition{c})
	if err != nil {
		return nil, err
	}
	c = list[0]
	var shown bool
	if err := q.QueryRow(ctx, `SELECT status = $2 AND archived_at IS NULL FROM events WHERE id = $1`, c.EventID, event.StatusPublished).Scan(&shown); err != nil {
		return nil, err
	}
	view := tableView(c, shown, now)
	if !view.to(AudienceParticipants) || view.State == TablePublished || c.shownStage().ID != st.ID {
		return out, nil
	}
	at := now
	if !view.until.IsZero() && view.until.Before(now) {
		at = view.until
	}
	solves, err := querySolves(ctx, q, competitionID, st, at)
	if err != nil {
		return nil, err
	}
	for id, task := range tasks {
		if task.Dynamic() {
			out[id] = task.Worth(solves[id])
		}
	}
	return out, nil
}

func (s *PostgresFlags) Mine(ctx context.Context, competitionID, stageID, person uuid.UUID, public bool) (out MyTasks, err error) {
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		entrant, status, err := ownPlace(ctx, tx, competitionID, stageID, person)
		if err != nil {
			return err
		}
		now, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		st, err := queryStage(ctx, tx, competitionID, stageID)
		if err != nil {
			return err
		}
		out = MyTasks{EntrantID: entrant, TryRefusal: st.flagRefusal(status, now), Tasks: []MyTask{}}
		out.CanTry = out.TryRefusal == ""
		if !st.showsTasks(status, now) {
			return nil
		}
		settings, ids := map[uuid.UUID]scoring.Task{}, st.itemIDs()
		for _, item := range st.liveItems() {
			if settings[item.ID], err = scoring.ReadTask(st.Config, item.Config); err != nil {
				return err
			}
		}
		worth, err := queryWorth(ctx, tx, competitionID, st, settings, public, now)
		if err != nil {
			return err
		}
		flags, err := queryFlags(ctx, tx, ids...)
		if err != nil {
			return err
		}
		hints, err := queryHints(ctx, tx, ids...)
		if err != nil {
			return err
		}
		opened, err := queryOpened(ctx, tx, entrant)
		if err != nil {
			return err
		}
		solved, err := querySolved(ctx, tx, st, entrant)
		if err != nil {
			return err
		}
		wrong, err := queryWrong(ctx, tx, st, entrant)
		if err != nil {
			return err
		}
		for _, item := range st.items {
			if item.ArchivedAt != nil {
				continue
			}
			task := MyTask{
				ItemID: item.ID, Key: item.Key, Name: item.Name, Ready: s.key.locked(flags[item.ID]),
				AttemptsLeft: attemptsLeft(settings[item.ID].MaxAttempts, wrong[item.ID]), Hints: []MyHint{},
			}
			if points, ok := worth[item.ID]; ok {
				task.Points = &points
			}
			if at, ok := solved[item.ID]; ok {
				task.SolvedAt = &at
			}
			for _, h := range hints[item.ID] {
				mine := MyHint{ID: h.ID, Cost: h.Cost}
				if opened[h.ID] {
					mine.Text = &h.Text
				}
				task.Hints = append(task.Hints, mine)
			}
			out.Tasks = append(out.Tasks, task)
		}
		return nil
	})
	return out, err
}

// tried is the task a person works on for their Entrant, under the locks of a
// write.
type tried struct {
	entrant uuid.UUID
	stage   Stage
	item    Item
	now     time.Time
	solved  bool
}

// lockTask holds the person's Entrant and the Competition (lockPlace), and
// refuses while the Stage takes no flags, and an Item that is not a live one of
// it.
func lockTask(ctx context.Context, tx pgx.Tx, competitionID, stageID, itemID, person uuid.UUID) (t tried, err error) {
	entrant, status, err := lockPlace(ctx, tx, competitionID, stageID, person)
	if err != nil {
		return t, err
	}
	t.entrant = entrant
	// The clock is read here, after every wait.
	if t.now, err = writtenAt(ctx, tx); err != nil {
		return t, err
	}
	if t.stage, err = queryStage(ctx, tx, competitionID, stageID); err != nil {
		return t, err
	}
	if refusal := t.stage.flagRefusal(status, t.now); refusal != "" {
		return t, refusal
	}
	if t.item, err = t.stage.liveItem(itemID); err != nil {
		return t, err
	}
	solved, err := querySolved(ctx, tx, t.stage, entrant)
	_, t.solved = solved[itemID]
	return t, err
}

// errFlagsChanged is a flag compared with the ones an organizer just replaced.
var errFlagsChanged = errors.New("competition: the task's flags changed")

func (s *PostgresFlags) Try(ctx context.Context, try FlagTry) (FlagResult, error) {
	for {
		// Compared before anything is locked, for a pattern has to be compiled.
		// What it gives is told only once nothing refuses the try.
		all, err := queryFlags(ctx, s.pool, try.ItemID)
		if err != nil {
			return FlagResult{}, err
		}
		flags, right := all[try.ItemID], false
		if s.key.locked(flags) {
			if right, err = s.key.opens(try.ItemID, flags, try.Flag); err != nil {
				return FlagResult{}, err
			}
		}
		if out, err := s.try(ctx, try, flags, right); !errors.Is(err, errFlagsChanged) {
			return out, err
		}
	}
}

// try writes that the flag is right or not, as it was compared with flags.
func (s *PostgresFlags) try(ctx context.Context, try FlagTry, flags []lockedFlag, right bool) (out FlagResult, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := lockTask(ctx, tx, try.CompetitionID, try.StageID, try.ItemID, try.Person)
		if err != nil {
			return err
		}
		set, err := queryFlags(ctx, tx, try.ItemID)
		if err != nil {
			return err
		}
		setting, err := scoring.ReadTask(t.stage.Config, t.item.Config)
		if err != nil {
			return err
		}
		all, err := queryWrong(ctx, tx, t.stage, t.entrant)
		if err != nil {
			return err
		}
		wrong := all[try.ItemID]
		switch {
		case t.solved:
			return TaskSolved
		case !slices.EqualFunc(set[try.ItemID], flags, lockedFlag.same):
			return errFlagsChanged
		case !s.key.locked(flags):
			return TaskNotReady
		case setting.MaxAttempts > 0 && wrong >= setting.MaxAttempts:
			return AttemptsUsed
		}
		if err := refuseHaste(ctx, tx, t, try.CompetitionID, setting.WrongPerMinute); err != nil {
			return err
		}
		out.Correct = right
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_flag_attempts (id, competition_id, stage_id, item_id, entrant_id, submitted_at, correct)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			uuid.New(), try.CompetitionID, try.StageID, try.ItemID, t.entrant, t.now, out.Correct); err != nil {
			return err
		}
		if out.Correct {
			// Nobody's name is on it: the Entrant solved the task.
			_, err = tx.Exec(ctx, `
				INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, item_id, verdict, occurred_at, recorded_at)
				VALUES ($1, $2, $3, $4, 'native', $5, 'accepted', $6, $6)`,
				uuid.New(), try.CompetitionID, try.StageID, t.entrant, try.ItemID, t.now)
		} else {
			wrong++
			_, err = tx.Exec(ctx, `
				INSERT INTO competition_flag_counts (item_id, entrant_id, wrong) VALUES ($1, $2, 1)
				ON CONFLICT (item_id, entrant_id) DO UPDATE SET wrong = competition_flag_counts.wrong + 1`, try.ItemID, t.entrant)
		}
		out.AttemptsLeft = attemptsLeft(setting.MaxAttempts, wrong)
		return err
	})
	if err != nil {
		return FlagResult{}, writeErr(err)
	}
	return out, nil
}

// refuseHaste is a FlagRateError once the Entrant tried so many wrong flags in
// the Stage within a minute.
func refuseHaste(ctx context.Context, tx pgx.Tx, t tried, competitionID uuid.UUID, perMinute int) error {
	var oldest time.Time
	err := tx.QueryRow(ctx, `
		SELECT submitted_at FROM competition_flag_attempts
		WHERE competition_id = $1 AND stage_id = $2 AND entrant_id = $3 AND NOT correct AND submitted_at > $4::timestamptz - interval '1 minute'
		ORDER BY submitted_at DESC OFFSET $5 LIMIT 1`, competitionID, t.stage.ID, t.entrant, t.now, perMinute-1).Scan(&oldest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &FlagRateError{RetryAfter: oldest.Add(time.Minute).Sub(t.now)}
}

func (s *PostgresFlags) OpenHint(ctx context.Context, competitionID, stageID, itemID, hintID, person uuid.UUID) (out MyHint, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := lockTask(ctx, tx, competitionID, stageID, itemID, person)
		if err != nil {
			return err
		}
		hints, err := queryHints(ctx, tx, itemID)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(hints[itemID], func(h TaskHint) bool { return h.ID == hintID })
		if at < 0 {
			return ErrHintNotFound
		}
		hint := hints[itemID][at]
		out = MyHint{ID: hint.ID, Cost: hint.Cost, Text: &hint.Text}
		opened, err := queryOpened(ctx, tx, t.entrant)
		if err != nil || opened[hintID] {
			return err
		}
		if t.solved {
			return TaskSolved
		}
		var adjustment *uuid.UUID
		if hint.Cost > 0 {
			cost := scoring.Points(hint.Cost) * scoring.Scale
			if err := covers(ctx, tx, competitionID, t, cost); err != nil {
				return err
			}
			adjustment = new(uuid.New())
			if _, err := tx.Exec(ctx, `
				INSERT INTO competition_adjustments (id, competition_id, stage_id, entrant_id, kind, value, reason, occurred_at, recorded_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)`,
				adjustment, competitionID, stageID, t.entrant, AdjustmentHint, int64(cost), "İpucu açıldı: "+t.item.Key, t.now); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO competition_hint_openings (hint_id, entrant_id, adjustment_id, opened_at) VALUES ($1, $2, $3, $4)`,
			hintID, t.entrant, adjustment, t.now)
		return err
	})
	if err != nil {
		return MyHint{}, writeErr(err)
	}
	return out, nil
}

// covers is HintTooDear unless the Entrant's score in the Stage is at least the
// cost.
func covers(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, t tried, cost scoring.Points) error {
	l, err := queryLedger(ctx, tx, competitionID)
	if err != nil {
		return err
	}
	standings, _, err := l.standings(t.stage)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(standings, func(s scoring.Standing) bool { return s.EntrantID == t.entrant })
	if at < 0 || standings[at].Score < cost {
		return HintTooDear
	}
	return nil
}
