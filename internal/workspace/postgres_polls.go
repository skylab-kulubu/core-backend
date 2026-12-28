package workspace

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// The polls' store (migration 20261222190000). team_poll_votes is read here
// only: to count, and for the caller's own votes. No query answers another
// person's vote, or who voted.

const pollColumns = `p.id, p.team_group_id, p.season_id, p.title, p.description, p.kind, p.weight_support, p.weight_neutral, p.weight_against,
	p.members_may_add, p.result_visibility, p.closes_at, p.closed_at, p.voters, p.outcome,
	COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_poll_scope sc WHERE sc.poll_id = p.id), '{}'),
	p.created_by, p.created_at, p.updated_at, p.archived_at`

func scanPoll(row pgx.Row) (Poll, error) {
	var p Poll
	var w Weights
	err := row.Scan(&p.ID, &p.TeamGroupID, &p.SeasonID, &p.Title, &p.Description, &p.Kind, &w.Support, &w.Neutral, &w.Against,
		&p.MembersMayAdd, &p.ResultVisibility, &p.ClosesAt, &p.ClosedAt, &p.voters, &p.Outcome, &p.Scope,
		&p.CreatedBy, &p.CreatedAt, &p.UpdatedAt, &p.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Poll{}, ErrNotFound
	}
	if err != nil {
		return Poll{}, err
	}
	if p.Kind == PollIdeas {
		p.Weights = &w
	}
	p.ClosesAt, p.CreatedAt, p.UpdatedAt = p.ClosesAt.UTC(), p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	for _, at := range []**time.Time{&p.ClosedAt, &p.ArchivedAt} {
		if *at != nil {
			u := (*at).UTC()
			*at = &u
		}
	}
	return p, nil
}

// weightsOf are the stored weights: a choice keeps the defaults, unused.
func weightsOf(p Poll) Weights {
	if p.Weights == nil {
		return DefaultWeights
	}
	return *p.Weights
}

// CreatePoll writes a new poll with its scope and first options.
func (s *PostgresStore) CreatePoll(ctx context.Context, p Poll, options []PollOption, by uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	w := weightsOf(p)
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_polls (id, team_group_id, season_id, title, description, kind, weight_support, weight_neutral, weight_against,
			members_may_add, result_visibility, closes_at, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $13, $14)`,
		p.ID, p.TeamGroupID, p.SeasonID, p.Title, p.Description, p.Kind, w.Support, w.Neutral, w.Against,
		p.MembersMayAdd, p.ResultVisibility, p.ClosesAt, by, p.CreatedAt); err != nil {
		return err
	}
	if err := writeScope(ctx, tx, "team_poll_scope", "poll_id", p.ID, p.Scope); err != nil {
		return err
	}
	for i, o := range options {
		if err := insertOption(ctx, tx, p.ID, o, i, by, p.CreatedAt); err != nil {
			return err
		}
	}
	if err := queueWork(ctx, tx, s.notify().Polls, mailoutbox.KindTeamPollOpened, p.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func insertOption(ctx context.Context, tx pgx.Tx, pollID uuid.UUID, o PollOption, position int, by uuid.UUID, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO team_poll_options (id, poll_id, position, title, description, link, proposed_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, o.ID, pollID, position, o.Title, o.Description, o.Link, by, now)
	return err
}

// GetPoll reads one poll of the Team, archived or not.
func (s *PostgresStore) GetPoll(ctx context.Context, teamID, id uuid.UUID) (Poll, error) {
	return scanPoll(s.pool.QueryRow(ctx, `SELECT `+pollColumns+` FROM team_polls p WHERE p.id = $1 AND p.team_group_id = $2`, id, teamID))
}

// PollFilter narrows ListPolls.
type PollFilter struct {
	Team     uuid.UUID
	Status   PollStatus
	SeasonID *uuid.UUID
	Archived bool
	// Now decides whether a poll past its date is closed.
	Now time.Time
}

// ListPolls lists the Team's polls, the last to close first, at most 500.
func (s *PostgresStore) ListPolls(ctx context.Context, f PollFilter) ([]Poll, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+pollColumns+` FROM team_polls p
		WHERE p.team_group_id = $1
		  AND ($2 = '' OR ($2 = 'open') = (p.closed_at IS NULL AND p.closes_at > $3))
		  AND ($4::uuid IS NULL OR p.season_id = $4)
		  AND ($5 OR p.archived_at IS NULL)
		ORDER BY COALESCE(p.closed_at, p.closes_at) DESC, p.id LIMIT 500`, f.Team, string(f.Status), f.Now, f.SeasonID, f.Archived)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPoll)
}

// PollOptions are the polls' options with their counts (the votes' while a
// poll is open, the written totals once it closed), person's own votes and
// the task made from each while it is not archived.
func (s *PostgresStore) PollOptions(ctx context.Context, polls []uuid.UUID, person uuid.UUID) ([]PollOption, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.poll_id, o.position, o.title, o.description, o.link, o.proposed_by,
			(SELECT k.id FROM team_tasks k WHERE k.id = o.task_id AND k.archived_at IS NULL), o.created_at,
			(SELECT mv.value FROM team_poll_votes mv WHERE mv.option_id = o.id AND mv.user_id = $2),
			CASE WHEN p.closed_at IS NULL THEN n.support ELSE COALESCE(t.support, 0) END,
			CASE WHEN p.closed_at IS NULL THEN n.neutral ELSE COALESCE(t.neutral, 0) END,
			CASE WHEN p.closed_at IS NULL THEN n.against ELSE COALESCE(t.against, 0) END
		FROM team_poll_options o
		JOIN team_polls p ON p.id = o.poll_id
		LEFT JOIN team_poll_option_totals t ON t.option_id = o.id
		CROSS JOIN LATERAL (
			SELECT count(*) FILTER (WHERE v.value = 1) AS support, count(*) FILTER (WHERE v.value = 0) AS neutral,
				count(*) FILTER (WHERE v.value = -1) AS against
			FROM team_poll_votes v WHERE v.option_id = o.id
		) n
		WHERE o.poll_id = ANY($1::uuid[]) AND o.archived_at IS NULL
		ORDER BY o.poll_id, o.position`, polls, person)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (PollOption, error) {
		o := PollOption{Result: &OptionResult{}}
		err := row.Scan(&o.ID, &o.pollID, &o.position, &o.Title, &o.Description, &o.Link, &o.ProposedBy.UserID, &o.TaskID, &o.CreatedAt,
			&o.Mine, &o.Result.Support, &o.Result.Neutral, &o.Result.Against)
		o.CreatedAt = o.CreatedAt.UTC()
		return o, err
	})
}

// votersSQL counts the people who voted on the options poll still has.
func votersSQL(poll string) string {
	return `(SELECT count(DISTINCT v.user_id) FROM team_poll_votes v JOIN team_poll_options o ON o.id = v.option_id
		WHERE o.poll_id = ` + poll + ` AND o.archived_at IS NULL)`
}

// PollVoters is how many people voted in each poll: a number only. A closed
// poll keeps its own (team_polls.voters).
func (s *PostgresStore) PollVoters(ctx context.Context, polls []uuid.UUID) (map[uuid.UUID]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT p.id, COALESCE(p.voters, `+votersSQL("p.id")+`) FROM team_polls p WHERE p.id = ANY($1::uuid[])`, polls)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]int{}
	var id uuid.UUID
	var n int
	_, err = pgx.ForEachRow(rows, []any{&id, &n}, func() error { out[id] = n; return nil })
	return out, err
}

// changePoll runs change on the poll held in tx: alone with exclusive, so a
// close never misses a vote being written; beside other votes without. An
// archived poll takes no change.
func (s *PostgresStore) changePoll(ctx context.Context, id uuid.UUID, exclusive bool, change func(pgx.Tx, Poll) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	lock := "SHARE"
	if exclusive {
		lock = "UPDATE"
	}
	p, err := scanPoll(tx.QueryRow(ctx, `SELECT `+pollColumns+` FROM team_polls p WHERE p.id = $1 FOR `+lock+` OF p`, id))
	if err != nil {
		return err
	}
	if p.ArchivedAt != nil {
		return problem(http.StatusConflict, CodePollArchived, "the poll is archived")
	}
	if err := change(tx, p); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func pollClosed() error { return problem(http.StatusConflict, CodePollClosed, "the poll is closed") }

// UpdatePoll writes what apply makes of the stored poll while it is open.
// The visibility stays once somebody voted: they voted under it.
func (s *PostgresStore) UpdatePoll(ctx context.Context, id, by uuid.UUID, now time.Time, apply func(Poll) (Poll, error)) error {
	return s.changePoll(ctx, id, true, func(tx pgx.Tx, stored Poll) error {
		if stored.closedBy(now) {
			return pollClosed()
		}
		p, err := apply(stored)
		if err != nil {
			return err
		}
		if p.ResultVisibility != stored.ResultVisibility {
			var voted bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_poll_votes v JOIN team_poll_options o ON o.id = v.option_id WHERE o.poll_id = $1)`, id).Scan(&voted); err != nil {
				return err
			}
			if voted {
				return problem(http.StatusConflict, CodePollHasVotes, "people voted already: when the results are shown stays as it is")
			}
		}
		w := weightsOf(p)
		_, err = tx.Exec(ctx, `UPDATE team_polls SET title = $2, description = $3, weight_support = $4, weight_neutral = $5, weight_against = $6,
			members_may_add = $7, result_visibility = $8, closes_at = $9, updated_by = $10, updated_at = $11 WHERE id = $1`,
			id, p.Title, p.Description, w.Support, w.Neutral, w.Against, p.MembersMayAdd, p.ResultVisibility, p.ClosesAt, by, now)
		return err
	})
}

// WriteOutcome writes what was decided once the poll closed.
func (s *PostgresStore) WriteOutcome(ctx context.Context, id uuid.UUID, outcome string, by uuid.UUID, now time.Time) error {
	return s.changePoll(ctx, id, true, func(tx pgx.Tx, stored Poll) error {
		if !stored.closedBy(now) {
			return problem(http.StatusConflict, CodePollNotClosed, "the poll is open; close it with its outcome")
		}
		_, err := tx.Exec(ctx, `UPDATE team_polls SET outcome = $2, updated_by = $3, updated_at = $4 WHERE id = $1`, id, outcome, by, now)
		return err
	})
}

// AddOption adds o to an open poll: a member's only while it lets them.
func (s *PostgresStore) AddOption(ctx context.Context, id uuid.UUID, o PollOption, by uuid.UUID, manager bool, now time.Time) error {
	return s.changePoll(ctx, id, true, func(tx pgx.Tx, stored Poll) error {
		if stored.closedBy(now) {
			return pollClosed()
		}
		if !manager && !stored.MembersMayAdd {
			return problem(http.StatusForbidden, CodeOptionsClosed, "this poll takes no option from its members")
		}
		var live, own, next int
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE archived_at IS NULL), count(*) FILTER (WHERE archived_at IS NULL AND proposed_by = $2),
				COALESCE(max(position) + 1, 0) FROM team_poll_options WHERE poll_id = $1`, id, by).
			Scan(&live, &own, &next); err != nil {
			return err
		}
		if live >= MaxPollOptions {
			return &ProblemError{Status: http.StatusConflict, Code: CodeTooManyOptions, Detail: "a poll holds at most 100 options",
				Fields: map[string]any{"max": MaxPollOptions}}
		}
		if !manager && own >= MaxOwnOptions {
			return &ProblemError{Status: http.StatusConflict, Code: CodeTooManyOwnOptions, Detail: "a member adds at most 10 options to a poll",
				Fields: map[string]any{"max": MaxOwnOptions}}
		}
		return insertOption(ctx, tx, id, o, next, by, now)
	})
}

// RemoveOption archives an option of an open poll and deletes its votes.
func (s *PostgresStore) RemoveOption(ctx context.Context, id, option, by uuid.UUID, now time.Time) error {
	return s.changePoll(ctx, id, true, func(tx pgx.Tx, stored Poll) error {
		if stored.closedBy(now) {
			return pollClosed()
		}
		tag, err := tx.Exec(ctx, `UPDATE team_poll_options SET archived_at = $3, archived_by = $4 WHERE id = $2 AND poll_id = $1 AND archived_at IS NULL`,
			id, option, now, by)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `DELETE FROM team_poll_votes WHERE option_id = $1`, option)
		return err
	})
}

// Vote writes person's vote on an option of an open poll, or deletes it (nil
// value). On a single choice it takes the place of any other of theirs: two
// sent at once are taken one after the other. A person whose account is
// being erased has none (404, as after it).
func (s *PostgresStore) Vote(ctx context.Context, id, option, person uuid.UUID, value *int, now time.Time) error {
	return s.changePoll(ctx, id, false, func(tx pgx.Tx, stored Poll) error {
		if stored.closedBy(now) {
			return pollClosed()
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('team_poll_votes/' || $1::text || '/' || $2::text, 0))`, id, person); err != nil {
			return err
		}
		var there bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_poll_options WHERE id = $1 AND poll_id = $2 AND archived_at IS NULL)`, option, id).Scan(&there); err != nil {
			return err
		}
		if !there {
			return problem(http.StatusNotFound, CodeOptionUnknown, "the poll has no such option")
		}
		if value == nil {
			_, err := tx.Exec(ctx, `DELETE FROM team_poll_votes WHERE option_id = $1 AND user_id = $2`, option, person)
			return err
		}
		if stored.Kind == PollSingle {
			if _, err := tx.Exec(ctx, `DELETE FROM team_poll_votes v USING team_poll_options o
				WHERE o.id = v.option_id AND o.poll_id = $1 AND v.user_id = $2 AND v.option_id <> $3`, id, person, option); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `INSERT INTO team_poll_votes (option_id, user_id, value, voted_at)
			SELECT $1::uuid, $2::uuid, $3::smallint, $4::timestamptz WHERE `+eraseFreeSQL("$2::uuid")+`
			ON CONFLICT (option_id, user_id) DO UPDATE SET value = EXCLUDED.value, voted_at = EXCLUDED.voted_at`, option, person, *value, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// closePoll writes, in tx, an open poll's totals and its close: after it the
// results are the totals', and the votes may go.
func closePoll(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_poll_option_totals (option_id, support, neutral, against)
		SELECT o.id, count(*) FILTER (WHERE v.value = 1), count(*) FILTER (WHERE v.value = 0), count(*) FILTER (WHERE v.value = -1)
		FROM team_poll_options o LEFT JOIN team_poll_votes v ON v.option_id = o.id
		WHERE o.poll_id = $1 AND o.archived_at IS NULL GROUP BY o.id`, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE team_polls p SET closed_at = $2, voters = `+votersSQL("p.id")+` WHERE p.id = $1`, id, at)
	return err
}

// ClosePoll closes an open poll by hand.
func (s *PostgresStore) ClosePoll(ctx context.Context, id uuid.UUID, outcome string, by uuid.UUID, now time.Time) error {
	return s.changePoll(ctx, id, true, func(tx pgx.Tx, stored Poll) error {
		if stored.closedBy(now) {
			return pollClosed()
		}
		if err := closePoll(ctx, tx, id, now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE team_polls SET closed_by = $2, outcome = $3, updated_by = $2, updated_at = $4 WHERE id = $1`, id, by, outcome, now)
		return err
	})
}

// CloseDuePolls closes the polls whose date is past, archived ones too, each
// at its date, and answers how many. Replicas at once close none twice.
func (s *PostgresStore) CloseDuePolls(ctx context.Context, now time.Time) (int, error) {
	closed := 0
	for {
		done, err := s.closeOneDue(ctx, now)
		if err != nil || !done {
			return closed, err
		}
		closed++
	}
}

func (s *PostgresStore) closeOneDue(ctx context.Context, now time.Time) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	var at time.Time
	err = tx.QueryRow(ctx, `SELECT id, closes_at FROM team_polls WHERE closed_at IS NULL AND closes_at <= $1
		ORDER BY closes_at LIMIT 1 FOR UPDATE SKIP LOCKED`, now).Scan(&id, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := closePoll(ctx, tx, id, at); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// SetPollArchived archives a poll or takes the archive back.
func (s *PostgresStore) SetPollArchived(ctx context.Context, id uuid.UUID, archived bool, by uuid.UUID, now time.Time) error {
	if archived {
		return s.changePoll(ctx, id, true, func(tx pgx.Tx, _ Poll) error {
			_, err := tx.Exec(ctx, `UPDATE team_polls SET archived_at = $2, archived_by = $3, updated_by = $3, updated_at = $2 WHERE id = $1`, id, now, by)
			return err
		})
	}
	tag, err := s.pool.Exec(ctx, `UPDATE team_polls SET archived_at = NULL, archived_by = NULL, updated_by = $2, updated_at = $3
		WHERE id = $1 AND archived_at IS NOT NULL`, id, by, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return problem(http.StatusConflict, CodePollNotArchived, "the poll is not archived")
	}
	return nil
}

// OptionToTask writes t, a draft, from an option of a closed poll and links
// the two; an option whose task still stands makes no second one.
func (s *PostgresStore) OptionToTask(ctx context.Context, id, option uuid.UUID, t Task, now time.Time) error {
	return s.changePoll(ctx, id, true, func(tx pgx.Tx, stored Poll) error {
		if !stored.closedBy(now) {
			return problem(http.StatusConflict, CodePollNotClosed, "an option becomes a task once the poll closed")
		}
		var o PollOption
		var standing *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT o.title, o.description, o.link,
				(SELECT t.id FROM team_tasks t WHERE t.id = o.task_id AND t.archived_at IS NULL)
			FROM team_poll_options o WHERE o.id = $1 AND o.poll_id = $2 AND o.archived_at IS NULL`, option, id).
			Scan(&o.Title, &o.Description, &o.Link, &standing)
		if errors.Is(err, pgx.ErrNoRows) {
			return problem(http.StatusNotFound, CodeOptionUnknown, "the poll has no such option")
		}
		if err != nil {
			return err
		}
		if standing != nil {
			return &ProblemError{Status: http.StatusConflict, Code: CodeOptionHasTask, Detail: "the option has a task already",
				Fields: map[string]any{"taskId": *standing}}
		}
		if err := insertTask(ctx, tx, taskFromOption(t, o)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE team_poll_options SET task_id = $2 WHERE id = $1`, option, t.ID)
		return err
	})
}
