package event_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// copyDatabase is a migrated database with a source Event that has a day,
// Sessions, door staff, an Event template binding and Competitions.
type copyDatabase struct {
	pool     *pgxpool.Pool
	store    *event.PostgresStore
	svc      event.Service
	source   event.Event
	yk       authz.Principal
	staff    uuid.UUID
	template uuid.UUID
}

func newCopyDatabase(t *testing.T) copyDatabase {
	t.Helper()
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	users := user.NewService(user.NewPostgresStore(pool))
	actor, staff := uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{actor: "yk@example.test", staff: "kapi@example.test"} {
		if _, _, err := users.Ensure(ctx, id, user.Profile{Email: email}); err != nil {
			t.Fatal(err)
		}
	}
	store := event.NewPostgresStore(pool).CopyCompetitionsWith(competition.CopyForEvent(scoring.StrategyRubric, scoring.StrategyMetric, scoring.StrategyCTF))
	d := copyDatabase{
		pool: pool, store: store,
		svc:   event.NewService(store, authz.NewAuthorizer(authz.DefaultPolicy())),
		yk:    authz.Principal{ID: actor.String(), Groups: []string{"/UYELER/YK"}},
		staff: staff,
	}
	var err error
	d.source, err = store.Create(ctx, event.Event{
		Name: "Gecekodu 2026", Location: "YTÜ", OwnerTeam: "WEBLAB",
		StartDate: stamp("2026-03-14T19:00:00+03:00"), EndDate: stamp("2026-03-15T03:00:00+03:00"),
		DoorStaffIDs: []uuid.UUID{staff},
	})
	if err != nil {
		t.Fatal(err)
	}
	day, err := store.CreateDay(ctx, event.Day{EventID: d.source.ID, Name: "Cumartesi", StartDate: stamp("2026-03-14T19:00:00+03:00")})
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Açılış", "Kapanış"} {
		created, err := store.CreateSession(ctx, event.Session{EventDayID: day.ID, Title: title, SpeakerName: "Ada", SessionType: "talk",
			StartTime: stamp("2026-03-14T20:00:00+03:00"), EndTime: stamp("2026-03-14T21:00:00+03:00"), Cancelled: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE sessions SET cancelled = true WHERE id = $1`, created.ID); err != nil {
			t.Fatal(err)
		}
	}
	d.template = uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO certificate_templates (id, name, owner_team) VALUES ($1, 'Gecekodu', 'WEBLAB')`, d.template)
	exec(`INSERT INTO certificate_template_bindings (id, scope, scope_key, template_id) VALUES ($1, 'event', $2, $3)`, uuid.New(), d.source.ID.String(), d.template)
	// A Competition with two stages, an entrant and a score; a cancelled
	// one; an archived one.
	running, archived := uuid.New(), uuid.New()
	exec(`INSERT INTO competitions (id, event_id, name, description, entrant_mode, team_min, team_max, status, public_results) VALUES ($1, $2, 'CTF', 'Bayrak yakala', 'both', 2, 4, 'running', false)`, running, d.source.ID)
	exec(`INSERT INTO competitions (id, event_id, name, status, cancel_reason) VALUES ($1, $2, 'İptal', 'cancelled', 'Gerekçe')`, uuid.New(), d.source.ID)
	exec(`INSERT INTO competitions (id, event_id, name, archived_at) VALUES ($1, $2, 'Arşiv', now())`, archived, d.source.ID)
	stage := uuid.New()
	exec(`INSERT INTO competition_stages (id, competition_id, position, name, strategy, config, config_version, starts_at, ends_at)
		VALUES ($1, $2, 1, 'Ön eleme', 'manual', '{"max": 10}', 2, $3, $4)`, stage, running, stamp("2026-03-14T20:00:00+03:00"), stamp("2026-03-14T22:00:00+03:00"))
	exec(`INSERT INTO competition_stages (id, competition_id, position, name, strategy) VALUES ($1, $2, 2, 'Final', 'manual')`, uuid.New(), running)
	exec(`INSERT INTO competition_items (id, stage_id, position, key, name, config, archived_at)
		VALUES (gen_random_uuid(), $1, 1, 'A', 'Köprüler', '{"points": 5}', NULL), (gen_random_uuid(), $1, 2, 'B', '', '{}', now()), (gen_random_uuid(), $1, 3, 'C', '', '{}', NULL)`, stage)
	entrant := uuid.New()
	exec(`INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, entrant, running)
	exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value) VALUES ($1, $2, $3, $4, 'manual', 5000)`, uuid.New(), running, stage, entrant)
	return d
}

func (d copyDatabase) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := d.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// One transaction writes the Event, its door staff, days, Sessions, template
// binding and Competitions; the Season is the narrowest current one the
// new start falls in.
func TestPostgresCopy(t *testing.T) {
	d := newCopyDatabase(t)
	ctx := context.Background()
	seasons := map[string]uuid.UUID{}
	for _, s := range []struct {
		name       string
		start, end *time.Time
		archived   bool
	}{
		{"geniş", stamp("2026-09-01T00:00:00+03:00"), stamp("2028-06-30T00:00:00+03:00"), false},
		{"dar", stamp("2026-09-01T00:00:00+03:00"), stamp("2027-06-30T00:00:00+03:00"), false},
		{"arşiv", stamp("2027-03-01T00:00:00+03:00"), stamp("2027-03-31T00:00:00+03:00"), true},
		{"sonsuz", stamp("2027-01-01T00:00:00+03:00"), nil, false},
	} {
		id := uuid.New()
		seasons[s.name] = id
		if _, err := d.pool.Exec(ctx, `INSERT INTO seasons (id, name, start_date, end_date, archived_at) VALUES ($1, $2, $3, $4, CASE WHEN $5 THEN now() END)`,
			id, s.name, s.start, s.end, s.archived); err != nil {
			t.Fatal(err)
		}
	}
	in := copyIn("Gecekodu 2027", "2027-03-13T19:00:00+03:00")
	in.IncludeDoorStaff, in.IncludeCompetitions = true, true
	got, fresh, err := d.svc.Copy(ctx, d.yk, d.source.ID, in)
	if err != nil || !fresh || len(got.Skipped) != 0 {
		t.Fatalf("copy: %+v %v %v", got.Skipped, fresh, err)
	}
	c := got.Event
	if c.Status != event.StatusDraft || c.Active || c.CopiedFromEventID == nil || *c.CopiedFromEventID != d.source.ID ||
		c.SeasonID == nil || *c.SeasonID != seasons["dar"] || !c.EndDate.Equal(*stamp("2027-03-14T03:00:00+03:00")) ||
		!slices.Equal(c.DoorStaffIDs, []uuid.UUID{d.staff}) {
		t.Fatalf("copy %+v", c)
	}
	if n := d.count(t, `SELECT count(*) FROM sessions s JOIN event_days d ON d.id = s.event_day_id
		WHERE d.event_id = $1 AND NOT s.cancelled AND s.start_time = $2`, c.ID, stamp("2027-03-13T20:00:00+03:00")); n != 2 {
		t.Fatalf("sessions %d", n)
	}
	if n := d.count(t, `SELECT count(*) FROM certificate_template_bindings WHERE scope = 'event' AND scope_key = $1 AND template_id = $2`, c.ID.String(), d.template); n != 1 {
		t.Fatalf("binding %d", n)
	}
	var name, description, mode, status string
	var public bool
	var least, most int
	var createdBy *uuid.UUID
	if err := d.pool.QueryRow(ctx, `SELECT name, description, entrant_mode, team_min, team_max, status, public_results, created_by FROM competitions WHERE event_id = $1 AND name = 'CTF'`, c.ID).
		Scan(&name, &description, &mode, &least, &most, &status, &public, &createdBy); err != nil {
		t.Fatal(err)
	}
	if description != "Bayrak yakala" || mode != "both" || least != 2 || most != 4 || status != "draft" || public || createdBy == nil || createdBy.String() != d.yk.ID {
		t.Fatalf("competition %s %s %s %v", description, mode, status, createdBy)
	}
	// The cancelled one comes back a draft without its reason; the archived
	// one stays behind.
	if n := d.count(t, `SELECT count(*) FROM competitions WHERE event_id = $1 AND status = 'draft' AND cancel_reason = '' AND archived_at IS NULL`, c.ID); n != 2 {
		t.Fatalf("competitions %d", n)
	}
	if n := d.count(t, `SELECT count(*) FROM competitions WHERE event_id = $1 AND name = 'Arşiv'`, c.ID); n != 0 {
		t.Fatal("archived competition copied")
	}
	if n := d.count(t, `SELECT count(*) FROM competition_stages st JOIN competitions c ON c.id = st.competition_id
		WHERE c.event_id = $1 AND c.name = 'CTF' AND (
			(st.position = 1 AND st.name = 'Ön eleme' AND st.config = '{"max": 10}' AND st.config_version = 2
				AND st.starts_at = $2 AND st.ends_at = $3)
			OR (st.position = 2 AND st.starts_at IS NULL))`, c.ID, stamp("2027-03-13T20:00:00+03:00"), stamp("2027-03-13T22:00:00+03:00")); n != 2 {
		t.Fatalf("stages %d", n)
	}
	// The first stage's questions, but the archived one.
	if n := d.count(t, `SELECT count(*) FROM competition_items i JOIN competition_stages st ON st.id = i.stage_id JOIN competitions c ON c.id = st.competition_id
		WHERE c.event_id = $1 AND st.position = 1 AND i.archived_at IS NULL AND (
			(i.position = 1 AND i.key = 'A' AND i.name = 'Köprüler' AND i.config = '{"points": 5}') OR (i.position = 2 AND i.key = 'C'))`, c.ID); n != 2 {
		t.Fatalf("questions %d", n)
	}
	// Each copy's lifecycle record starts with where it came from.
	if n := d.count(t, `SELECT count(*) FROM competition_audit_events a
		JOIN competitions c ON c.id = a.competition_id
		JOIN competitions source ON source.id = (a.data ->> 'competitionId')::uuid AND source.name = c.name
		WHERE c.event_id = $1 AND a.kind = 'copied_from' AND a.actor_id = $2 AND source.event_id = (a.data ->> 'eventId')::uuid
			AND source.event_id = $3`, c.ID, d.yk.ID, d.source.ID); n != 2 {
		t.Fatalf("copied_from rows %d", n)
	}
	for _, table := range []string{"competition_entrants", "competition_submissions"} {
		if n := d.count(t, `SELECT count(*) FROM `+table+` x JOIN competitions c ON c.id = x.competition_id WHERE c.event_id = $1`, c.ID); n != 0 {
			t.Fatalf("%s copied: %d", table, n)
		}
	}
	// Retried: the same copy, nothing written twice.
	again, fresh, err := d.svc.Copy(ctx, d.yk, d.source.ID, in)
	if err != nil || fresh || again.Event.ID != c.ID || d.count(t, `SELECT count(*) FROM events WHERE copied_from_event_id = $1`, d.source.ID) != 1 {
		t.Fatalf("again %v %v", fresh, err)
	}
	if _, _, err := d.store.Copy(ctx, event.CopyPlan{Source: d.source.ID, Event: event.Event{ID: c.ID, Name: "x", OwnerTeam: "WEBLAB", StartDate: stamp("2027-01-01T00:00:00Z")}}); !errors.Is(err, event.ErrConflict) {
		t.Fatalf("store, id taken: %v", err)
	}
}

// What the copier may not write, or the template's team refuses, is left
// out and named; the copy is made.
func TestPostgresCopySkips(t *testing.T) {
	d := newCopyDatabase(t)
	ctx := context.Background()
	leader := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	in := copyIn("Kopya", "2027-03-13T19:00:00+03:00")
	in.IncludeDoorStaff, in.IncludeCompetitions = true, true
	// A WEBLAB Leader binds templates, manages Competitions and assigns
	// door staff (S3; docs/co-organizers.md).
	got, _, err := d.svc.Copy(ctx, leader, d.source.ID, in)
	if err != nil || len(got.Skipped) != 0 {
		t.Fatalf("leader: %v %v", got.Skipped, err)
	}
	// Another team's template does not serve WEBLAB.
	if _, err := d.pool.Exec(ctx, `UPDATE certificate_templates SET owner_team = 'ARTLAB' WHERE id = $1`, d.template); err != nil {
		t.Fatal(err)
	}
	got, _, err = d.svc.Copy(ctx, d.yk, d.source.ID, copyIn("Kopya 2", "2027-03-13T19:00:00+03:00"))
	if err != nil || !slices.Equal(got.Skipped, []string{event.SkippedCertificateTemplate}) {
		t.Fatalf("template: %v %v", got.Skipped, err)
	}
	if n := d.count(t, `SELECT count(*) FROM certificate_template_bindings WHERE scope_key = $1`, got.Event.ID.String()); n != 0 {
		t.Fatalf("binding written: %d", n)
	}
	// Asked to leave the certificate template out: named, not written.
	in3 := copyIn("Kopya 3", "2027-03-13T19:00:00+03:00")
	in3.SkipCertificateTemplate = true
	if _, err := d.pool.Exec(ctx, `UPDATE certificate_templates SET owner_team = 'WEBLAB' WHERE id = $1`, d.template); err != nil {
		t.Fatal(err)
	}
	got, _, err = d.svc.Copy(ctx, d.yk, d.source.ID, in3)
	if err != nil || !slices.Equal(got.Skipped, []string{event.SkippedCertificateTemplate}) {
		t.Fatalf("left out: %v %v", got.Skipped, err)
	}
	if n := d.count(t, `SELECT count(*) FROM certificate_template_bindings WHERE scope_key = $1`, got.Event.ID.String()); n != 0 {
		t.Fatalf("binding written when left out: %d", n)
	}
	// Not asked for, Competitions are not copied and not named.
	if n := d.count(t, `SELECT count(*) FROM competitions WHERE event_id = $1`, got.Event.ID); n != 0 {
		t.Fatalf("competitions %d", n)
	}
}

// The external registration link and the attendee note are written only
// when asked for; an older client's copy has neither.
func TestPostgresCopyExternalRegistrationAndAttendeeNote(t *testing.T) {
	d := newCopyDatabase(t)
	ctx := context.Background()
	if _, err := d.pool.Exec(ctx, `UPDATE events SET external_registration_url = 'https://forms.office.com/r/abc', attendee_note = 'Wi-Fi: SKYLAB' WHERE id = $1`, d.source.ID); err != nil {
		t.Fatal(err)
	}
	stored := func(id uuid.UUID) (link, note string) {
		t.Helper()
		if err := d.pool.QueryRow(ctx, `SELECT external_registration_url, attendee_note FROM events WHERE id = $1`, id).Scan(&link, &note); err != nil {
			t.Fatal(err)
		}
		return link, note
	}
	in := copyIn("İkisi de", "2027-03-13T19:00:00+03:00")
	in.IncludeExternalRegistration, in.IncludeAttendeeNote = true, true
	got, _, err := d.svc.Copy(ctx, d.yk, d.source.ID, in)
	if err != nil || len(got.Skipped) != 0 || got.Event.ExternalRegistrationURL != "https://forms.office.com/r/abc" {
		t.Fatalf("both: %v %v %q", got.Skipped, err, got.Event.ExternalRegistrationURL)
	}
	if link, note := stored(got.Event.ID); link != "https://forms.office.com/r/abc" || note != "Wi-Fi: SKYLAB" {
		t.Fatalf("both stored: %q %q", link, note)
	}
	got, _, err = d.svc.Copy(ctx, d.yk, d.source.ID, copyIn("Eski istemci", "2027-03-13T19:00:00+03:00"))
	if err != nil {
		t.Fatal(err)
	}
	if link, note := stored(got.Event.ID); link != "" || note != "" {
		t.Fatalf("not asked, stored: %q %q", link, note)
	}
	in = copyIn("Yalnız not", "2027-03-13T19:00:00+03:00")
	in.IncludeAttendeeNote = true
	got, _, err = d.svc.Copy(ctx, d.yk, d.source.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if link, note := stored(got.Event.ID); link != "" || note != "Wi-Fi: SKYLAB" {
		t.Fatalf("note only, stored: %q %q", link, note)
	}
	// A refused note is named and not written.
	policy := authz.DefaultPolicy()
	policy.EventPermissions["WEBLAB"] = map[authz.Action][]authz.Level{
		authz.Create: {authz.LevelLeader, authz.LevelMember},
		authz.Update: {authz.LevelLeader},
		authz.Delete: {authz.LevelLeader},
	}
	member := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	in = copyIn("Üye", "2027-03-13T19:00:00+03:00")
	in.IncludeExternalRegistration, in.IncludeAttendeeNote = true, true
	got, _, err = event.NewService(d.store, authz.NewAuthorizer(policy)).Copy(ctx, member, d.source.ID, in)
	if err != nil || !slices.Contains(got.Skipped, event.SkippedAttendeeNote) {
		t.Fatalf("member: %v %v", got.Skipped, err)
	}
	if link, note := stored(got.Event.ID); link != "https://forms.office.com/r/abc" || note != "" {
		t.Fatalf("member stored: %q %q", link, note)
	}
}

// A failure halfway leaves nothing behind: no Event, no day, no Session.
func TestPostgresCopyIsOneTransaction(t *testing.T) {
	d := newCopyDatabase(t)
	ctx := context.Background()
	if _, err := d.pool.Exec(ctx, `
		CREATE FUNCTION refuse_closing() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.title = 'Kapanış' THEN RAISE EXCEPTION 'refused'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER refuse_closing BEFORE INSERT ON sessions FOR EACH ROW EXECUTE FUNCTION refuse_closing();`); err != nil {
		t.Fatal(err)
	}
	in := copyIn("Kopya", "2027-03-13T19:00:00+03:00")
	in.IncludeDoorStaff, in.IncludeCompetitions = true, true
	if _, _, err := d.svc.Copy(ctx, d.yk, d.source.ID, in); err == nil {
		t.Fatal("copy passed the refusal")
	}
	for _, sql := range []string{
		`SELECT count(*) FROM events WHERE id = $1`,
		`SELECT count(*) FROM event_days WHERE event_id = $1`,
		`SELECT count(*) FROM event_door_staff WHERE event_id = $1`,
	} {
		if n := d.count(t, sql, in.ID); n != 0 {
			t.Fatalf("%s: %d", sql, n)
		}
	}
	if n := d.count(t, `SELECT count(*) FROM sessions WHERE title = 'Açılış'`); n != 1 {
		t.Fatalf("sessions %d", n)
	}
}

// Into another Owner team the template binding follows the
// binding rule for that team: a template of the source's team stays
// behind, one of no team comes along.
func TestPostgresCopyIntoAnotherTeam(t *testing.T) {
	d := newCopyDatabase(t)
	ctx := context.Background()
	in := copyIn("ArtLab kopyası", "2027-03-13T19:00:00+03:00")
	in.OwnerTeam, in.IncludeDoorStaff, in.IncludeCompetitions = "ARTLAB", true, true
	got, _, err := d.svc.Copy(ctx, d.yk, d.source.ID, in)
	if err != nil || got.Event.OwnerTeam != "ARTLAB" || !slices.Equal(got.Skipped, []string{event.SkippedCertificateTemplate}) {
		t.Fatalf("copy: %s %v %v", got.Event.OwnerTeam, got.Skipped, err)
	}
	if n := d.count(t, `SELECT count(*) FROM competitions WHERE event_id = $1`, got.Event.ID); n != 2 {
		t.Fatalf("competitions %d", n)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE certificate_templates SET owner_team = '' WHERE id = $1`, d.template); err != nil {
		t.Fatal(err)
	}
	in = copyIn("İkinci", "2027-03-13T19:00:00+03:00")
	in.OwnerTeam = "ARTLAB"
	got, _, err = d.svc.Copy(ctx, d.yk, d.source.ID, in)
	if err != nil || len(got.Skipped) != 0 || d.count(t, `SELECT count(*) FROM certificate_template_bindings WHERE scope_key = $1`, got.Event.ID.String()) != 1 {
		t.Fatalf("no-team template: %v %v", got.Skipped, err)
	}
}

// A Stage of a strategy that is off is scored by hand in the copy.
func TestPostgresCopyWhileAStrategyIsOff(t *testing.T) {
	d := newCopyDatabase(t)
	ctx := t.Context()
	for name, c := range map[string]struct {
		strategy, config string
		off              []string
		want             string
	}{
		"Jüri açıkken":    {scoring.StrategyRubric, `{"preset": "weighted"}`, []string{scoring.StrategyMetric, scoring.StrategyCTF}, `rubric {"preset": "weighted"} 2`},
		"Jüri kapalıyken": {scoring.StrategyRubric, `{"preset": "weighted"}`, []string{scoring.StrategyRubric}, `manual {} 0`},
		"Ölçü açıkken":    {scoring.StrategyMetric, `{"metric": "rmse"}`, []string{scoring.StrategyRubric, scoring.StrategyCTF}, `metric {"metric": "rmse"} 2`},
		"Ölçü kapalıyken": {scoring.StrategyMetric, `{"metric": "rmse"}`, []string{scoring.StrategyRubric, scoring.StrategyMetric}, `manual {} 0`},
		"CTF açıkken":     {scoring.StrategyCTF, `{"preset": "ctfd-static"}`, []string{scoring.StrategyRubric, scoring.StrategyMetric}, `ctf {"preset": "ctfd-static"} 2`},
		"CTF kapalıyken":  {scoring.StrategyCTF, `{"preset": "ctfd-static"}`, []string{scoring.StrategyRubric, scoring.StrategyCTF}, `manual {} 0`},
	} {
		if _, err := d.pool.Exec(ctx, `UPDATE competition_stages st SET strategy = $1, config = $2::jsonb FROM competitions c
			WHERE c.id = st.competition_id AND c.event_id = $3 AND st.name = 'Ön eleme'`, c.strategy, c.config, d.source.ID); err != nil {
			t.Fatal(err)
		}
		d.store.CopyCompetitionsWith(competition.CopyForEvent(c.off...))
		in := copyIn(name, "2027-03-13T19:00:00+03:00")
		in.IncludeCompetitions = true
		copied, _, err := d.svc.Copy(ctx, d.yk, d.source.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if err := d.pool.QueryRow(ctx, `SELECT concat_ws(' ', strategy, config, (SELECT count(*) FROM competition_items i WHERE i.stage_id = st.id))
			FROM competition_stages st JOIN competitions c ON c.id = st.competition_id WHERE c.event_id = $1 AND st.name = 'Ön eleme'`, copied.Event.ID).Scan(&got); err != nil || got != c.want {
			t.Errorf("%s: %q, want %q (%v)", name, got, c.want, err)
		}
	}
}

// A copy with its door staff queues their door staff mail while the mail is
// on (docs/door-staff-mail.md): they are new to the copy. Off, or without
// the door staff, nothing is queued.
func TestPostgresCopyQueuesTheDoorStaffMail(t *testing.T) {
	d := newCopyDatabase(t)
	ctx := context.Background()
	queued := func(eventID uuid.UUID) int {
		t.Helper()
		return d.count(t, `SELECT count(*) FROM door_staff_notifications WHERE event_id = $1 AND user_id = $2`, eventID, d.staff)
	}
	copyWith := func(name, start string, staff bool) uuid.UUID {
		t.Helper()
		in := copyIn(name, start)
		in.IncludeDoorStaff = staff
		got, _, err := d.svc.Copy(ctx, d.yk, d.source.ID, in)
		if err != nil {
			t.Fatalf("copy %s: %v", name, err)
		}
		return got.Event.ID
	}

	off := copyWith("Kapalıyken", "2027-03-13T19:00:00+03:00", true)
	if n := queued(off); n != 0 {
		t.Fatalf("queued %d while the mail is off", n)
	}

	d.store.NotifyDoorStaff(true)
	on := copyWith("Açıkken", "2027-04-13T19:00:00+03:00", true)
	if n := queued(on); n != 1 {
		t.Fatalf("queued %d, want the copied door staff", n)
	}
	if n := d.count(t, `SELECT count(*) FROM event_door_staff WHERE event_id = $1`, on); n != 1 {
		t.Fatalf("door staff %d", n)
	}
	without := copyWith("Görevlisiz", "2027-05-13T19:00:00+03:00", false)
	if n := queued(without); n != 0 {
		t.Fatalf("queued %d for a copy without door staff", n)
	}
}
