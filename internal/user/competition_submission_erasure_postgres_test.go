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

// What a person handed in for a Competition goes with their account
// (docs/competition-submissions.md "Account erasure"): everything of an
// Entrant nobody else is in, or only people whose accounts went before, a
// guest's too; and of a team, the links they handed in and the files they
// uploaded, whoever handed them in again. A teammate's version and file, also
// one the person handed in again, another Entrant's and every version's number,
// time and status stay, without them. A version left with nothing is emptied.
func TestAnonymizationClearsWhatThePersonHandedIn(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, mate, gone, organizer := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{person: "person@example.test", mate: "mate@example.test", gone: "gone@example.test", organizer: "org@example.test"} {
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
	type holder struct {
		owner *uuid.UUID
		guest string
	}
	// An Event each: a person holds one Ticket of an Event.
	stages := map[uuid.UUID][2]uuid.UUID{}
	entrant := func(kind string, holders ...holder) uuid.UUID {
		event, competition, stage, id := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'Game Jam', 'YTÜ', 'AGC')`, event)
		exec(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Jam')`, competition, event)
		exec(`INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 1, 'manual')`, stage, competition)
		exec(`INSERT INTO competition_submission_settings (stage_id, competition_id, closes_at, accepts_links, accepts_files, max_files, max_file_mib, file_types, updated_by)
			VALUES ($1, $2, now(), true, false, 1, 1, '{}', $3)`, stage, competition, person)
		exec(`INSERT INTO competition_entrants (id, competition_id, kind) VALUES ($1, $2, $3)`, id, competition, kind)
		for _, h := range holders {
			ticket := uuid.New()
			exec(`INSERT INTO tickets (id, event_id, ticket_type, owner_id, guest_first_name, guest_email)
				VALUES ($1, $2, CASE WHEN $3::uuid IS NULL THEN 'GUEST' ELSE 'REGISTERED' END, $3, $4, $4)`, ticket, event, h.owner, h.guest)
			exec(`INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id) VALUES ($1, $2, $3)`, id, competition, ticket)
		}
		stages[id] = [2]uuid.UUID{competition, stage}
		return id
	}
	media := func(by uuid.UUID) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, uploaded_by)
			VALUES ($1, 'oyun.zip', 'application/zip', $2, 8, 'FILE', 'competition_submission', 'pending', $3)`, id, "files/"+id.String(), by)
		return id
	}
	version := func(entrant uuid.UUID, n int, by uuid.UUID, as string, files ...uuid.UUID) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, links, submitted_by, submitted_as, submitted_at, status, status_reason, status_by)
			VALUES ($1, $2, $3, $4, $5, '{https://github.com/x/y}', $6, $7, now(), 'rejected', 'Eksik', $8)`,
			id, stages[entrant][0], stages[entrant][1], entrant, n, by, as, person)
		for i, file := range files {
			exec(`INSERT INTO competition_submission_files (version_id, media_id, position) VALUES ($1, $2, $3)`, id, file, i)
		}
		return id
	}
	filesOnly := func(id uuid.UUID) uuid.UUID {
		exec(`UPDATE competition_submission_versions SET links = '{}' WHERE id = $1`, id)
		return id
	}
	alone := entrant("individual", holder{owner: &person})
	guest := entrant("individual", holder{guest: "Person@Example.test"})
	team := entrant("team", holder{owner: &person}, holder{owner: &mate})
	last := entrant("team", holder{owner: &person}, holder{owner: &gone})
	other := entrant("individual", holder{owner: &mate})
	carried, mates, given := media(person), media(mate), media(person)
	type left struct {
		links   bool
		files   int
		removed bool
	}
	emptied := left{removed: true}
	want := map[uuid.UUID]left{
		version(alone, 1, person, "entrant", media(person)):         emptied,
		version(alone, 2, organizer, "organizer", media(organizer)): emptied,
		version(guest, 1, organizer, "organizer"):                   emptied,
		version(team, 1, person, "entrant", carried):                emptied,
		// Their file, handed in again by the teammate with one of their own.
		version(team, 2, mate, "entrant", carried, mates): {links: true, files: 1},
		// The teammate's file, handed in again by them.
		version(team, 3, person, "entrant", carried, mates):          {files: 1},
		filesOnly(version(team, 4, person, "entrant", mates)):        {files: 1},
		version(team, 5, person, "entrant", media(organizer)):        {files: 1},
		filesOnly(version(team, 6, mate, "entrant", carried)):        emptied,
		filesOnly(version(team, 7, organizer, "organizer", carried)): emptied,
		version(team, 8, organizer, "organizer"):                     {links: true},
		// And by an organizer for the team.
		version(team, 9, organizer, "organizer", carried): {links: true},
		// Their teammate's account went before theirs: nobody is left in it.
		version(last, 1, organizer, "organizer", media(organizer)): emptied,
		version(last, 2, gone, "entrant", media(person)):           emptied,
		// As an organizer they handed in and judged for somebody else.
		version(other, 1, person, "organizer", given): {links: true, files: 1},
		// And the Entrant sent that file again.
		version(other, 2, mate, "entrant", given): {links: true, files: 1},
	}
	for i, id := range []uuid.UUID{gone, person} {
		var kept bool
		if err := pool.QueryRow(ctx, `SELECT bool_and(content_removed_at IS NULL) FROM competition_submission_versions WHERE entrant_id = $1`, last).Scan(&kept); err != nil || !kept {
			t.Errorf("after %d of the team's two accounts both versions are kept: %v (%v)", i, kept, err)
		}
		if _, err := users.RequestDeletion(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		if err := users.AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range want {
		var links, reason, removed, named bool
		var files int
		var status string
		if err := pool.QueryRow(ctx, `SELECT links <> '{}', status_reason <> '', content_removed_at IS NOT NULL, status,
			COALESCE(submitted_by = $2, false) OR status_by IS NOT NULL,
			(SELECT count(*) FROM competition_submission_files WHERE version_id = $1)
			FROM competition_submission_versions WHERE id = $1`, id, person).Scan(&links, &reason, &removed, &status, &named, &files); err != nil {
			t.Fatal(err)
		}
		if links != want.links || reason == want.removed || removed != want.removed || files != want.files || named || status != "rejected" {
			t.Errorf("version %s: links %v, reason %v, removed %v, files %d, names them %v, %s; want %+v", id, links, reason, removed, files, named, status, want)
		}
	}
	var settings int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_submission_settings WHERE updated_by IS NOT NULL`).Scan(&settings); err != nil || settings != 0 {
		t.Errorf("%d settings still name them (%v)", settings, err)
	}
}
