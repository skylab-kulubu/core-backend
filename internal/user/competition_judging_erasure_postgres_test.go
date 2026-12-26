package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// A judge's account goes (docs/competition-judging.md "Account erasure"):
// their scores stay without their name or comments, but for one on an Entrant
// they are in themselves, which counts no more. A comment on what the person
// handed in goes with it, also where a teammate's file keeps the version; one on
// somebody else's submission stays.
func TestAnonymizationForgetsTheJudge(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, mate, outsider := uuid.New(), uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{person: "person@example.test", mate: "mate@example.test", outsider: "outsider@example.test"} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: email}); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	jam := func() (event, competition, stage uuid.UUID) {
		event, competition, stage = uuid.New(), uuid.New(), uuid.New()
		exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'Game Jam', 'YTÜ', 'AGC')`, event)
		exec(`INSERT INTO competitions (id, event_id, name, created_by) VALUES ($1, $2, 'Jam', $3)`, competition, event, person)
		exec(`INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 1, 'rubric')`, stage, competition)
		return event, competition, stage
	}
	event, competition, stage := jam()
	judge := func(competition, id, by uuid.UUID) uuid.UUID {
		row := uuid.New()
		exec(`INSERT INTO competition_judges (id, competition_id, user_id, assigned_by, assigned_at) VALUES ($1, $2, $3, $4, now())`, row, competition, id, by)
		return row
	}
	theirs, mates := judge(competition, person, mate), judge(competition, mate, person)
	teamsEvent, teams, teamsStage := jam()
	third := judge(teams, outsider, mate)
	exec(`UPDATE competition_judges SET revoked_at = now(), revoked_by = $2, scores_excluded_at = now(), scores_excluded_by = $2 WHERE id = $1`, third, person)
	// entrant is one of owner, with what they handed in.
	entrant := func(owner uuid.UUID) uuid.UUID {
		id, ticket, version := uuid.New(), uuid.New(), uuid.New()
		exec(`INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, id, competition)
		exec(`INSERT INTO tickets (id, event_id, ticket_type, owner_id) VALUES ($1, $2, 'REGISTERED', $3)`, ticket, event, owner)
		exec(`INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id) VALUES ($1, $2, $3)`, id, competition, ticket)
		exec(`INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, links, submitted_by, submitted_as, submitted_at)
			VALUES ($1, $2, $3, $4, 1, '{https://github.com/x/y}', $5, 'entrant', now())`, version, competition, stage, id, owner)
		return version
	}
	own, others := entrant(person), entrant(mate)
	// kept is the person's version in a team with mate, whose file stays in it.
	kept, team, file := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO competition_entrants (id, competition_id, kind, team_name) VALUES ($1, $2, 'team', 'Kediler')`, team, teams)
	for _, owner := range []uuid.UUID{person, mate} {
		ticket := uuid.New()
		exec(`INSERT INTO tickets (id, event_id, ticket_type, owner_id) VALUES ($1, $2, 'REGISTERED', $3)`, ticket, teamsEvent, owner)
		exec(`INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id) VALUES ($1, $2, $3)`, team, teams, ticket)
	}
	exec(`INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, links, submitted_by, submitted_as, submitted_at)
		VALUES ($1, $2, $3, $4, 1, '{https://github.com/x/y}', $5, 'entrant', now())`, kept, teams, teamsStage, team, person)
	exec(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, uploaded_by)
		VALUES ($1, 'oyun.zip', 'application/zip', $2, 8, 'FILE', 'competition_submission', 'pending', $3)`, file, "files/"+file.String(), mate)
	exec(`INSERT INTO competition_submission_files (version_id, media_id, position) VALUES ($1, $2, 0)`, kept, file)
	card := func(judge, version uuid.UUID) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO competition_judge_scores (id, judge_id, version_id, scores, comment, recorded_at) VALUES ($1, $2, $3, '{"a": 7000}', 'Güzel', now())`, id, judge, version)
		return id
	}
	type left struct{ counts, comment bool }
	want := map[uuid.UUID]left{
		card(theirs, others): {true, false},
		card(theirs, own):    {false, false},
		card(mates, own):     {true, false},
		card(mates, others):  {true, true},
		card(third, kept):    {true, false},
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range want {
		var got left
		if err := pool.QueryRow(ctx, `SELECT revoked_at IS NULL, comment <> '' FROM competition_judge_scores WHERE id = $1 AND scores = '{"a": 7000}'`, id).Scan(&got.counts, &got.comment); err != nil || got != want {
			t.Errorf("scorecard %s: %+v (%v), want %+v", id, got, err, want)
		}
	}
	var forgotten, stays bool
	if err := pool.QueryRow(ctx, `SELECT revoked_by IS NULL AND scores_excluded_by IS NULL AND scores_excluded_at IS NOT NULL,
		EXISTS (SELECT 1 FROM competition_submission_files WHERE version_id = $2) FROM competition_judges WHERE id = $1`, third, kept).Scan(&forgotten, &stays); err != nil || !forgotten || !stays {
		t.Errorf("who left a judge's scores out: forgotten %t; the teammate's file there: %t (%v)", forgotten, stays, err)
	}
	for id, want := range map[uuid.UUID][3]bool{theirs: {false, true, false}, mates: {true, false, true}} {
		var got [3]bool
		if err := pool.QueryRow(ctx, `SELECT user_id IS NOT NULL, assigned_by IS NOT NULL, revoked_at IS NULL FROM competition_judges WHERE id = $1`, id).Scan(&got[0], &got[1], &got[2]); err != nil || got != want {
			t.Errorf("judge %s: named, assigned by, judging %v (%v), want %v", id, got, err, want)
		}
	}
}
