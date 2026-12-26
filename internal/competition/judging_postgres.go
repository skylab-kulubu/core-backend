package competition

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// querySeats are the Competitions the person judges and may see, as Mine shows
// an Entrant theirs, or only competitionID; the Event that starts last first.
func querySeats(ctx context.Context, q querier, person uuid.UUID, competitionID *uuid.UUID) ([]judgeSeat, error) {
	rows, err := q.Query(ctx, `
		SELECT j.id, j.stage_ids, c.id, c.name, c.status, ev.id, ev.name, ev.start_date, ev.end_date,
			EXISTS (SELECT 1 FROM competition_results r WHERE r.competition_id = c.id)
		FROM competition_judges j
		JOIN competitions c ON c.id = j.competition_id
		JOIN events ev ON ev.id = c.event_id
		WHERE j.user_id = $1 AND j.revoked_at IS NULL AND ($2::uuid IS NULL OR c.id = $2)
		  AND c.status <> 'draft' AND c.archived_at IS NULL AND c.status_before_event_cancel IS DISTINCT FROM 'draft'
		  AND ev.status <> 'draft' AND ev.archived_at IS NULL
		ORDER BY ev.start_date DESC NULLS LAST, c.created_at DESC, c.id`, person, competitionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (judgeSeat, error) {
		s := judgeSeat{person: person}
		err := row.Scan(&s.id, &s.stageIDs, &s.competition.ID, &s.competition.Name, &s.competition.Status,
			&s.event.ID, &s.event.Name, &s.event.StartDate, &s.event.EndDate, &s.published)
		return s, err
	})
}

// judgedSQL is whether judges score the version: one handed in after the first
// result was published is scored by nobody, and takes no score off the one
// before it.
func judgedSQL(version string) string {
	return `NOT EXISTS (SELECT 1 FROM competition_results r WHERE r.competition_id = ` + version + `.competition_id AND r.published_at < ` + version + `.submitted_at)`
}

// versionKey is a version as the history names it.
type versionKey struct {
	stageID, entrantID uuid.UUID
	version            int
}

// queryGone are the versions of the Competition an organizer took out before the
// first result was published, and since when: the first of the decisions after
// which it was never back. They are in the history, and one from after the
// result moves no score. It is a query of its own, since one that joins them to
// the scores is planned as if there were a handful of either.
func queryGone(ctx context.Context, q querier, competitionID uuid.UUID) (map[versionKey]time.Time, error) {
	rows, err := q.Query(ctx, `
		SELECT (a.data->>'stageId')::uuid, (a.data->>'entrantId')::uuid, (a.data->>'version')::int, a.data->>'to' IN ('pending', 'accepted'), a.at
		FROM competition_audit_events a
		WHERE a.competition_id = $1 AND a.kind = 'submission_status'
		  AND NOT EXISTS (SELECT 1 FROM competition_results r WHERE r.competition_id = a.competition_id AND r.published_at < a.at)
		ORDER BY a.at, a.id`, competitionID)
	if err != nil {
		return nil, err
	}
	gone := map[versionKey]time.Time{}
	var v versionKey
	var in bool
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&v.stageID, &v.entrantID, &v.version, &in, &at}, func() error {
		if _, out := gone[v]; in {
			delete(gone, v)
		} else if !out {
			gone[v] = at
		}
		return nil
	})
	return gone, err
}

// queryDocket is the Competition's, with one judge's cards and recusals, or
// with everybody's.
func queryDocket(ctx context.Context, q querier, competitionID uuid.UUID, judgeID *uuid.UUID) (docket, error) {
	d := docket{entrants: map[uuid.UUID]Entrant{}, recused: map[[2]uuid.UUID]bool{}, cards: map[[2]uuid.UUID]judgeCard{}}
	of := []Competition{{ID: competitionID}}
	if err := stagesOf(ctx, q, of); err != nil {
		return d, err
	}
	if err := itemsOf(ctx, q, of); err != nil {
		return d, err
	}
	for _, st := range of[0].Stages {
		if st.judged() {
			d.stages = append(d.stages, st)
		}
	}
	if len(d.stages) == 0 {
		return d, nil
	}
	entrants, err := queryEntrants(ctx, q, competitionID)
	if err != nil {
		return d, err
	}
	for _, e := range entrants {
		d.entrants[e.ID] = e
	}
	gone, err := queryGone(ctx, q, competitionID)
	if err != nil {
		return d, err
	}
	rows, err := q.Query(ctx, `
		SELECT v.id, v.stage_id, v.entrant_id, v.version, v.submitted_at, v.content_removed_at IS NOT NULL
		FROM competition_submission_versions v
		WHERE v.competition_id = $1 AND v.version = (SELECT max(l.version) FROM competition_submission_versions l
			WHERE l.stage_id = v.stage_id AND l.entrant_id = v.entrant_id AND `+judgedSQL("l")+`)
		ORDER BY v.submitted_at, v.id`, competitionID)
	if err != nil {
		return d, err
	}
	if d.last, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (v lastVersion, err error) {
		err = row.Scan(&v.id, &v.stageID, &v.entrantID, &v.version, &v.submittedAt, &v.emptied)
		_, out := gone[versionKey{v.stageID, v.entrantID, v.version}]
		v.stands = !out
		return v, err
	}); err != nil {
		return d, err
	}
	rows, err = q.Query(ctx, `
		SELECT r.judge_id, r.entrant_id FROM competition_judge_recusals r JOIN competition_judges j ON j.id = r.judge_id
		WHERE j.competition_id = $1 AND ($2::uuid IS NULL OR j.id = $2)`, competitionID, judgeID)
	if err != nil {
		return d, err
	}
	var judge, about uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&judge, &about}, func() error {
		d.recused[[2]uuid.UUID{judge, about}] = true
		return nil
	}); err != nil {
		return d, err
	}
	rows, err = q.Query(ctx, `
		SELECT s.judge_id, s.version_id, s.id, s.scores, COALESCE(s.pick, 0), s.comment, s.recorded_at
		FROM competition_judge_scores s JOIN competition_judges j ON j.id = s.judge_id
		WHERE j.competition_id = $1 AND ($2::uuid IS NULL OR j.id = $2) AND s.revoked_at IS NULL`, competitionID, judgeID)
	if err != nil {
		return d, err
	}
	var card judgeCard
	var kept []byte
	_, err = pgx.ForEachRow(rows, []any{&judge, &about, &card.id, &kept, &card.pick, &card.comment, &card.at}, func() (err error) {
		card.points, err = pointsOf(kept)
		d.cards[[2]uuid.UUID{judge, about}] = card
		return err
	})
	return d, err
}

// pointsOf reads competition_judge_scores.scores.
func pointsOf(kept []byte) (map[uuid.UUID]scoring.Points, error) {
	var thousandths map[uuid.UUID]int64
	if err := json.Unmarshal(kept, &thousandths); err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]scoring.Points, len(thousandths))
	for item, points := range thousandths {
		out[item] = scoring.Points(points)
	}
	return out, nil
}

func (s *PostgresStore) JudgedScores(ctx context.Context, competitionID uuid.UUID) ([]JudgedScore, error) {
	return queryJudgedScores(ctx, s.pool, competitionID)
}

func queryJudgedScores(ctx context.Context, q querier, competitionID uuid.UUID) ([]JudgedScore, error) {
	rows, err := q.Query(ctx, `
		SELECT s.id, v.stage_id, s.judge_id, v.entrant_id, v.version, s.scores, COALESCE(s.pick, 0), s.recorded_at,
			LEAST(s.revoked_at, later.submitted_at, j.scores_excluded_at)
		FROM competition_judge_scores s
		JOIN competition_judges j ON j.id = s.judge_id
		JOIN competition_submission_versions v ON v.id = s.version_id
		LEFT JOIN competition_submission_versions later
			ON later.stage_id = v.stage_id AND later.entrant_id = v.entrant_id AND later.version = v.version + 1 AND `+judgedSQL("later")+`
		WHERE j.competition_id = $1 AND NOT EXISTS (
			SELECT 1 FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
			WHERE m.entrant_id = v.entrant_id AND t.owner_id = j.user_id)
		ORDER BY s.recorded_at, s.id`, competitionID)
	if err != nil {
		return nil, err
	}
	var of []versionKey
	scores, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (g JudgedScore, err error) {
		var version int
		var kept []byte
		if err := row.Scan(&g.ID, &g.StageID, &g.JudgeID, &g.EntrantID, &version, &kept, &g.Pick, &g.RecordedAt, &g.RevokedAt); err != nil {
			return g, err
		}
		of = append(of, versionKey{g.StageID, g.EntrantID, version})
		g.Points, err = pointsOf(kept)
		return g, err
	})
	// Without a score, as where nobody judges, no decision moves one.
	if err != nil || len(scores) == 0 {
		return scores, err
	}
	gone, err := queryGone(ctx, q, competitionID)
	if err != nil {
		return nil, err
	}
	for i := range scores {
		g := &scores[i]
		if at, out := gone[of[i]]; out && (g.RevokedAt == nil || at.Before(*g.RevokedAt)) {
			g.RevokedAt = &at
		}
	}
	return scores, nil
}

func (s *PostgresJudging) Unscored(ctx context.Context, person, competitionID uuid.UUID) (out []uuid.UUID, err error) {
	err = s.read(ctx, func(tx pgx.Tx) error {
		seats, err := querySeats(ctx, tx, person, &competitionID)
		if err != nil || len(seats) == 0 || seats[0].refusal() != nil {
			return err
		}
		d, err := queryDocket(ctx, tx, competitionID, &seats[0].id)
		if err != nil {
			return err
		}
		queues, err := d.queues(seats[0])
		for _, q := range queues {
			if slices.ContainsFunc(q.Submissions, func(sub JudgingSubmission) bool { return !sub.Scored }) {
				out = append(out, q.ID)
			}
		}
		return err
	})
	return out, err
}

func (s *PostgresJudging) Progress(ctx context.Context, competitionID, stageID, reader uuid.UUID) (out JudgingProgress, err error) {
	err = s.read(ctx, func(tx pgx.Tx) error {
		if err := refuseCompetitor(ctx, tx, competitionID, reader); err != nil {
			return err
		}
		d, err := queryDocket(ctx, tx, competitionID, nil)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(d.stages, func(st Stage) bool { return st.ID == stageID })
		if at < 0 {
			return ErrStageNotFound
		}
		stage := d.stages[at]
		judges, err := queryJudges(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT published_at FROM competition_results WHERE competition_id = $1`, competitionID)
		if err != nil {
			return err
		}
		results, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
		if err != nil {
			return err
		}
		if len(results) > 0 {
			past, err := queryPast(ctx, tx, competitionID)
			if err != nil {
				return err
			}
			d, stage = d.asPublished(stage, past, results)
		}
		out, err = d.progress(judges, stage, len(results) > 0)
		return err
	})
	return out, err
}

func (s *PostgresJudging) JudgesNow(ctx context.Context, person uuid.UUID) (bool, error) {
	seats, err := querySeats(ctx, s.pool, person, nil)
	for _, seat := range seats {
		if seat.refusal() == nil {
			return true, nil
		}
	}
	return false, err
}

func (s *PostgresJudging) Queue(ctx context.Context, person uuid.UUID) ([]JudgingCompetition, error) {
	out := []JudgingCompetition{}
	err := s.read(ctx, func(tx pgx.Tx) error {
		seats, err := querySeats(ctx, tx, person, nil)
		if err != nil {
			return err
		}
		for _, seat := range seats {
			if seat.refusal() != nil {
				continue
			}
			d, err := queryDocket(ctx, tx, seat.competition.ID, &seat.id)
			if err != nil {
				return err
			}
			queues, err := d.queues(seat)
			if err != nil {
				return err
			}
			out = append(out, JudgingCompetition{Competition: seat.competition, Event: seat.event, Stages: queues})
		}
		return nil
	})
	return out, err
}

// read is one moment of the database.
func (s *PostgresJudging) read(ctx context.Context, do func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, do)
}

// judgedSubmission is a version whose Entrant the seat's judge judges.
type judgedSubmission struct {
	seat      judgeSeat
	stage     Stage
	entrantID uuid.UUID
	version   int
	docket    docket
	queue     JudgingQueue
	// at is its place in the queue, below 0 when it is not in it any more.
	at int
}

func (j judgedSubmission) card() (judgeCard, bool) {
	card, ok := j.docket.cards[[2]uuid.UUID{j.seat.id, j.queue.Submissions[j.at].ID}]
	return card, ok
}

// queryJudged is JudgeStore.Submission's decision, but for ErrSubmissionChanged.
func queryJudged(ctx context.Context, q querier, person, submissionID uuid.UUID) (judgedSubmission, error) {
	var out judgedSubmission
	var competitionID, stageID uuid.UUID
	err := q.QueryRow(ctx, `SELECT competition_id, stage_id, entrant_id, version FROM competition_submission_versions WHERE id = $1`, submissionID).
		Scan(&competitionID, &stageID, &out.entrantID, &out.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	seats, err := querySeats(ctx, q, person, &competitionID)
	if err != nil {
		return out, err
	}
	if len(seats) == 0 {
		return out, ErrNotFound
	}
	out.seat = seats[0]
	if out.docket, err = queryDocket(ctx, q, competitionID, &out.seat.id); err != nil {
		return out, err
	}
	for _, st := range out.docket.stages {
		if st.ID != stageID || !out.docket.open(out.seat, st, out.entrantID) {
			continue
		}
		if err := out.seat.refusal(); err != nil {
			return out, err
		}
		out.stage = st
		if out.queue, err = out.docket.queue(out.seat, st); err != nil {
			return out, err
		}
		out.at = -1
		for i, sub := range out.queue.Submissions {
			if sub.ID == submissionID {
				out.at = i
			}
		}
		return out, nil
	}
	return out, ErrNotFound
}

func (s *PostgresJudging) Submission(ctx context.Context, person, submissionID uuid.UUID) (out JudgingView, err error) {
	err = s.read(ctx, func(tx pgx.Tx) error {
		judged, err := queryJudged(ctx, tx, person, submissionID)
		if err != nil {
			return err
		}
		if judged.at < 0 {
			return ErrSubmissionChanged
		}
		found, err := selectSubmissions(ctx, tx, `v.id = $1`, submissionID)
		if err != nil {
			return err
		}
		out = JudgingView{JudgingSubmission: judged.queue.Submissions[judged.at], Competition: judged.seat.competition, Event: judged.seat.event,
			Stage: judged.queue.JudgingStage, Late: found[0].Late, Links: found[0].Links, Files: found[0].Files}
		if card, ok := judged.card(); ok {
			given := judged.queue.shown(card)
			out.Given = &given
		}
		return nil
	})
	return out, err
}

// holdJudged holds what decides on a judge's write until it is done: the
// Competition (its status, Stages, teams and published result), the judge, and
// the Entrant, who sends no other version meanwhile.
func holdJudged(ctx context.Context, tx pgx.Tx, person, submissionID uuid.UUID) error {
	var competitionID, entrantID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT competition_id, entrant_id FROM competition_submission_versions WHERE id = $1`, submissionID).Scan(&competitionID, &entrantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM competitions WHERE id = $1 FOR SHARE`, competitionID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM competition_judges WHERE competition_id = $1 AND user_id = $2 FOR NO KEY UPDATE`, competitionID, person); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT 1 FROM competition_entrants WHERE id = $1 FOR SHARE`, entrantID)
	return err
}

func (s *PostgresJudging) Score(ctx context.Context, person, submissionID uuid.UUID, in JudgeCardInput) (out JudgeCard, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := holdJudged(ctx, tx, person, submissionID); err != nil {
			return err
		}
		judged, err := queryJudged(ctx, tx, person, submissionID)
		if err != nil {
			return err
		}
		if judged.at < 0 {
			return ErrSubmissionChanged
		}
		card, err := judged.queue.card(in)
		if err != nil {
			return err
		}
		for _, v := range judged.docket.last {
			other := judged.docket.cards[[2]uuid.UUID{judged.seat.id, v.id}]
			if card.pick > 0 && other.pick == card.pick && v.id != submissionID && judged.docket.takes(judged.seat, judged.stage, v) {
				return ErrPickTaken
			}
		}
		old, given := judged.card()
		if given && old.same(card) && old.comment == card.comment {
			out = judged.queue.shown(old)
			return nil
		}
		if card.at, err = writtenAt(ctx, tx); err != nil {
			return err
		}
		if given {
			if _, err := tx.Exec(ctx, `UPDATE competition_judge_scores SET revoked_at = $2, comment = '' WHERE id = $1`, old.id, card.at); err != nil {
				return err
			}
		}
		thousandths := make(map[uuid.UUID]int64, len(card.points))
		for item, points := range card.points {
			thousandths[item] = int64(points)
		}
		kept, err := json.Marshal(thousandths)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_judge_scores (id, judge_id, version_id, scores, pick, comment, recorded_at)
			VALUES ($1, $2, $3, $4, NULLIF($5, 0), $6, $7)`,
			uuid.New(), judged.seat.id, submissionID, kept, card.pick, card.comment, card.at); err != nil {
			return err
		}
		out = judged.queue.shown(card)
		if given && !old.same(card) {
			if err := judged.rescored(ctx, tx, judged.entrantID, judged.version); err != nil {
				return err
			}
		}
		return judged.freePlace(ctx, tx, submissionID, card)
	})
	return out, writeErr(err)
}

// freePlace takes the place card has back from the submission the judge gave it
// before, which does not count now: it may come back.
func (j judgedSubmission) freePlace(ctx context.Context, tx pgx.Tx, submissionID uuid.UUID, card judgeCard) error {
	if card.pick == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		UPDATE competition_judge_scores s SET revoked_at = $5, comment = '' FROM competition_submission_versions v
		WHERE s.judge_id = $1 AND s.pick = $2 AND s.revoked_at IS NULL AND v.id = s.version_id AND v.stage_id = $3 AND v.id <> $4
			AND NOT EXISTS (SELECT 1 FROM competition_submission_versions l WHERE l.stage_id = v.stage_id AND l.entrant_id = v.entrant_id AND l.version > v.version)
		RETURNING v.entrant_id, v.version`, j.seat.id, card.pick, j.queue.ID, submissionID, card.at)
	if err != nil {
		return err
	}
	freed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Entrant uuid.UUID
		Version int
	}])
	for _, v := range freed {
		if err := j.rescored(ctx, tx, v.Entrant, v.Version); err != nil {
			return err
		}
	}
	return err
}

// rescored records that the judge changed what they had given the version.
func (j judgedSubmission) rescored(ctx context.Context, tx pgx.Tx, entrant uuid.UUID, version int) error {
	return audit.Record(ctx, tx, j.seat.competition.ID, audit.JudgeRescored, j.seat.actor(),
		audit.Data{JudgeID: &j.seat.id, StageID: &j.queue.ID, EntrantID: &entrant, Version: version})
}

// actor is the judge in the Competition's history.
func (s judgeSeat) actor() audit.Actor { return audit.Actor{ID: &s.person, Basis: audit.BasisJudge} }

func (s *PostgresJudging) Recuse(ctx context.Context, person, submissionID uuid.UUID) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := holdJudged(ctx, tx, person, submissionID); err != nil {
			return err
		}
		var already bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM competition_judge_recusals r
				JOIN competition_judges j ON j.id = r.judge_id AND j.user_id = $2 AND j.revoked_at IS NULL
				JOIN competition_submission_versions v ON v.entrant_id = r.entrant_id AND v.id = $1)`, submissionID, person).Scan(&already); err != nil || already {
			return err
		}
		judged, err := queryJudged(ctx, tx, person, submissionID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_judge_recusals (id, judge_id, entrant_id, recused_at) VALUES ($1, $2, $3, clock_timestamp())`,
			uuid.New(), judged.seat.id, judged.entrantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_judge_scores s SET revoked_at = clock_timestamp(), comment = ''
			FROM competition_submission_versions v
			WHERE v.id = s.version_id AND v.entrant_id = $2 AND s.judge_id = $1 AND s.revoked_at IS NULL`, judged.seat.id, judged.entrantID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, judged.seat.competition.ID, audit.JudgeRecused, judged.seat.actor(),
			audit.Data{JudgeID: &judged.seat.id, EntrantID: &judged.entrantID})
	}))
}
