package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/instagramimport"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// importTeams is a realm with one Team, WEBLAB.
type importTeams struct{}

func (importTeams) TeamPath(team string) (string, bool) {
	if strings.EqualFold(team, "WEBLAB") {
		return "/UYELER/ARGE/WEBLAB", true
	}
	return "", false
}
func (importTeams) SubTeams(string) []string { return nil }

// failingUploads fails the upload numbered failAt (1-based), once: a run cut
// off halfway.
type failingUploads struct {
	instagramimport.MediaUploader
	calls, failAt int
}

func (f *failingUploads) UploadForPurpose(ctx context.Context, p authz.Principal, purpose string, file media.UploadedFile) (media.Media, error) {
	f.calls++
	if f.calls == f.failAt {
		return media.Media{}, errors.New("the bucket is down")
	}
	return f.MediaUploader.UploadForPurpose(ctx, p, purpose, file)
}

type importFixture struct {
	pool    *pgxpool.Pool
	actor   uuid.UUID
	dir     string
	plan    string
	sha     string
	uploads *failingUploads
	deps    instagramImportDeps
	slept   []time.Duration
	clock   time.Time
}

func testImage(t *testing.T, kind string, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 16))
	for x := 0; x < 24; x++ {
		for y := 0; y < 16; y++ {
			img.Set(x, y, color.RGBA{R: shade, G: uint8(x * 10), B: uint8(y * 10), A: 255})
		}
	}
	var buf bytes.Buffer
	var err error
	if kind == "png" {
		err = png.Encode(&buf, img)
	} else {
		err = jpeg.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// newImportFixture writes a package of three Events (synthetic: no real
// person or post) and wires the command to a real database and a bucket in
// memory, the Event and Media services as the server makes them.
func newImportFixture(t *testing.T) *importFixture {
	t.Helper()
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	f := &importFixture{pool: pool, actor: uuid.New(), dir: t.TempDir(), clock: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, 'yk-uyesi@example.com')`, f.actor); err != nil {
		t.Fatal(err)
	}
	shade := uint8(0)
	image := func(key, nn, kind string, extra map[string]any) map[string]any {
		shade += 40
		data := testImage(t, kind, shade)
		file := "medya/" + key[:16] + "/" + nn + "." + map[string]string{"png": "png", "jpg": "jpg"}[kind]
		if err := os.MkdirAll(filepath.Join(f.dir, filepath.Dir(file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, file), data, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		ctype := map[string]string{"png": "image/png", "jpg": "image/jpeg"}[kind]
		out := map[string]any{"file": file, "sha256": hex.EncodeToString(sum[:]), "bytes": len(data), "contentType": ctype,
			"alt": "", "personFocus": false, "consentConfirmed": false}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	key := func(n int) string {
		sum := sha256.Sum256([]byte{byte(n)})
		return hex.EncodeToString(sum[:])
	}
	k1, k2, k3 := key(1), key(2), key(3)
	ev := func(k, name, start string, end any, teams []any, cover any, gallery []any) map[string]any {
		return map[string]any{
			"id": instagramimport.EventID(k).String(), "key": k, "sourceKeys": []any{k}, "postedAt": start,
			"name": name, "description": "Açıklama @ornek_kisi", "startDate": start, "endDate": end,
			"location": "Örnek Salon B-101", "ownerTeam": "YK", "coOrganizerTeams": teams, "cover": cover, "gallery": gallery,
		}
	}
	plan := map[string]any{
		"format": instagramimport.Format, "version": instagramimport.Version, "createdAt": "2026-12-04T08:00:00Z",
		"idNamespace": map[string]any{"url": instagramimport.NamespaceURL, "uuid": instagramimport.Namespace.String()},
		"events": []any{
			ev(k1, "Örnek Atölye Bir", "2025-03-12T16:00:00Z", "2025-03-12T19:00:00Z", []any{"WEBLAB"},
				image(k1, "01", "jpg", nil), []any{image(k1, "02", "png", nil), image(k1, "03", "jpg", nil)}),
			ev(k2, "Örnek Söyleşi İki", "2025-10-01T15:00:00Z", nil, []any{"SOCILAB"},
				nil, []any{image(k2, "01", "jpg", map[string]any{"personFocus": true}), image(k2, "02", "jpg", nil)}),
			ev(k3, "Örnek Eski Etkinlik", "2023-05-05T12:00:00Z", nil, []any{}, image(k3, "01", "jpg", nil), []any{}),
		},
		"news":    []any{map[string]any{"id": "ticket 19"}},
		"summary": map[string]any{},
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	f.plan = filepath.Join(f.dir, "plan.json")
	if err := os.WriteFile(f.plan, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	f.sha = hex.EncodeToString(sum[:])

	az := operatorAuthorizer{authz.NewAuthorizer(authz.DefaultPolicy())}
	mediaStore := media.NewPostgresStore(pool)
	mediaSvc := media.NewServiceWithOptions(mediaStore, media.NewMemoryBlob(), az, "https://cdn.example", media.ServiceOptions{})
	events := event.NewPostgresStore(pool)
	f.uploads = &failingUploads{MediaUploader: mediaSvc}
	pacer := &instagramimport.Pacer{Limit: 2, Window: 10 * time.Minute, Now: func() time.Time { return f.clock },
		Sleep: func(_ context.Context, d time.Duration) error {
			f.slept = append(f.slept, d)
			f.clock = f.clock.Add(d)
			return nil
		}}
	f.deps = instagramImportDeps{
		Users: user.NewPostgresStore(pool),
		Events: event.NewServiceWithOptions(events, az, event.ServiceOptions{
			Media: media.NewLinker(mediaStore), Teams: importTeams{}, CoOrganizersWrite: true,
		}),
		Stored: events, Media: mediaStore, Uploads: f.uploads,
		CoOrganizers: true, Why: "on", KnownTeam: func(code string) bool { _, ok := importTeams{}.TeamPath(code); return ok },
		TeamCodes: func() []string { return []string{"WEBLAB"} },
		Now:       func() time.Time { return f.clock }, Pacer: pacer,
	}
	return f
}

func (f *importFixture) run(t *testing.T, want int, extra ...string) string {
	t.Helper()
	args := append([]string{"-plan", f.plan, "-media", f.dir, "-actor", "yk-uyesi@example.com", "-expect-sha256", f.sha,
		"-optional-teams", "socilab,BIZBIZE"}, extra...)
	options, ok := parseInstagramImportFlags(args, &bytes.Buffer{})
	if !ok {
		t.Fatalf("flags %v refused", args)
	}
	var out bytes.Buffer
	if code := instagramImportCommand(context.Background(), options, &out, f.deps); code != want {
		t.Fatalf("%v: exit %d, want %d\n%s", extra, code, want, out.String())
	}
	// Counts and ids only: no name, description, place or address.
	for _, text := range []string{"Örnek", "Açıklama", "ornek_kisi", "Salon", "example.com"} {
		if strings.Contains(out.String(), text) {
			t.Fatalf("%v printed %q:\n%s", extra, text, out.String())
		}
	}
	return out.String()
}

func line(t *testing.T, out, key string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, key+": "); ok {
			return v
		}
	}
	t.Fatalf("no %q line in\n%s", key, out)
	return ""
}

func (f *importFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The import end to end against a real database: the dry run writes
// nothing; -apply cut off by a failing upload leaves a draft that the next
// -apply finishes without doubling its gallery; a third -apply writes
// nothing; the uploads keep the pace; no mail of any kind is queued.
func TestInstagramImportCommand(t *testing.T) {
	f := newImportFixture(t)
	ctx := context.Background()
	k1 := instagramimport.EventID(func() string { s := sha256.Sum256([]byte{1}); return hex.EncodeToString(s[:]) }())

	dry := f.run(t, 0, "-since", "2024-01-01")
	for k, v := range map[string]string{
		"plan_sha256": f.sha, "actor": f.actor.String(), "since": "2024-01-01", "events_plan": "3",
		"events_before_since": "1", "events_create": "2", "events_finish": "0", "images": "4",
		"images_withheld_no_consent": "1", "co_organizer_teams": "1", "news_rows_not_imported": "1",
		"co_organizer_team_codes_found": "WEBLAB", "co_organizer_teams_unknown_left_out": "1", "unknown_optional_team_codes": "SOCILAB",
		"package_images": "5", "result": "dry run",
	} {
		if got := line(t, dry, k); got != v {
			t.Errorf("dry run %s: %q, want %q", k, got, v)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM events`) + f.count(t, `SELECT count(*) FROM media`); n != 0 {
		t.Fatalf("the dry run wrote %d rows", n)
	}

	// The third upload (the first Event's second gallery image) fails: the
	// cover and the first gallery image are in, the Event is a draft.
	f.uploads.failAt = 3
	stopped := f.run(t, 1, "-since", "2024-01-01", "-apply")
	if !strings.Contains(stopped, "stopped: event "+k1.String()+": gallery") {
		t.Fatalf("stopped run:\n%s", stopped)
	}
	var status string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM events WHERE id = $1`, k1).Scan(&status); err != nil || status != "draft" {
		t.Fatalf("cut-off Event %q %v, want a draft", status, err)
	}
	if dry := f.run(t, 0, "-since", "2024-01-01"); line(t, dry, "events_finish") != "1" || line(t, dry, "events_create") != "1" ||
		line(t, dry, "images") != "2" {
		t.Fatalf("dry run after the cut:\n%s", dry)
	}

	applied := f.run(t, 0, "-since", "2024-01-01", "-apply")
	for k, v := range map[string]string{"events_create": "1", "events_finish": "1", "images_uploaded": "2", "result": "applied"} {
		if got := line(t, applied, k); got != v {
			t.Errorf("apply %s: %q, want %q", k, got, v)
		}
	}
	again := f.run(t, 0, "-since", "2024-01-01", "-apply")
	for k, v := range map[string]string{"events_create": "0", "events_finish": "0", "events_done": "2", "images_uploaded": "0"} {
		if got := line(t, again, k); got != v {
			t.Errorf("second apply %s: %q, want %q", k, got, v)
		}
	}

	// What the panel would show: published, in the past, YK's, published
	// by the actor, no form, capacity or mail.
	rows, err := f.pool.Query(ctx, `
		SELECT e.id, e.status, e.owner_team, e.published_by, e.feedback_auto_send, e.attendance_welcome_mail,
		       e.attendance_recorded_mail OR e.attendance_summary_mail, e.capacity, e.form_url, e.cover_image_id IS NOT NULL,
		       (SELECT count(*) FROM event_images i WHERE i.event_id = e.id), e.start_date < now()
		FROM events e ORDER BY e.start_date`)
	if err != nil {
		t.Fatal(err)
	}
	type stored struct {
		id                        uuid.UUID
		status, owner             string
		by                        *uuid.UUID
		feedback, welcome, record bool
		capacity                  int
		form                      string
		cover                     bool
		gallery                   int
		past                      bool
	}
	var got []stored
	for rows.Next() {
		var s stored
		if err := rows.Scan(&s.id, &s.status, &s.owner, &s.by, &s.feedback, &s.welcome, &s.record, &s.capacity, &s.form,
			&s.cover, &s.gallery, &s.past); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d Events, want 2 (the one before -since left out)", len(got))
	}
	for i, s := range got {
		if s.status != "published" || s.owner != "YK" || s.by == nil || *s.by != f.actor || s.feedback || s.welcome || s.record ||
			s.capacity != 0 || s.form != "" || !s.past {
			t.Errorf("Event %d: %+v", i, s)
		}
	}
	if !got[0].cover || got[0].gallery != 2 || got[1].cover || got[1].gallery != 1 {
		t.Fatalf("images: first cover %v gallery %d, second cover %v gallery %d", got[0].cover, got[0].gallery, got[1].cover, got[1].gallery)
	}
	if n := f.count(t, `SELECT count(*) FROM event_co_organizers WHERE event_id = $1 AND team_code = 'WEBLAB' AND visibility = 'co_organizer'`, k1); n != 1 {
		t.Fatalf("co-organizer rows %d", n)
	}
	// Each image once: the run cut off left none behind to upload again.
	if n := f.count(t, `SELECT count(*) FROM media WHERE uploaded_by = $1 AND purpose IN ('event_cover', 'event_gallery')`, f.actor); n != 4 {
		t.Fatalf("media rows %d, want 4", n)
	}
	// The pace: at most 2 uploads in 10 minutes here.
	if len(f.slept) == 0 {
		t.Fatal("the uploads never waited")
	}
	// No mail of any kind is queued: the Events have no Ticket, and the
	// command's stores queue no co-organizer or update notification.
	for _, table := range []string{"ticket_notifications", "co_organizer_notifications", "event_update_notifications",
		"event_status_mails", "event_reminder_mails", "feedback_mails", "attendance_mails", "door_staff_notifications"} {
		if n := f.count(t, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("%s: %d rows", table, n)
		}
	}
}

// Without -since every Event of the plan is imported; a wrong plan digest
// or an unknown person stops before anything is read or written.
func TestInstagramImportCommandRefuses(t *testing.T) {
	f := newImportFixture(t)
	if out := f.run(t, 0); line(t, out, "events_create") != "3" || line(t, out, "events_before_since") != "0" {
		t.Fatalf("no -since:\n%s", out)
	}
	options, _ := parseInstagramImportFlags([]string{"-plan", f.plan, "-media", f.dir, "-actor", f.actor.String(),
		"-expect-sha256", strings.Repeat("0", 64), "-apply"}, &bytes.Buffer{})
	var out bytes.Buffer
	if code := instagramImportCommand(context.Background(), options, &out, f.deps); code != 2 || !strings.Contains(out.String(), "not the expected") {
		t.Fatalf("wrong digest: exit %d\n%s", code, out.String())
	}
	// A co-organizer code that is not a Team stops the run unless it is
	// optional; the realm's codes are printed for the correction.
	options, _ = parseInstagramImportFlags([]string{"-plan", f.plan, "-media", f.dir, "-actor", f.actor.String(), "-apply"}, &bytes.Buffer{})
	out.Reset()
	if code := instagramImportCommand(context.Background(), options, &out, f.deps); code != 2 ||
		!strings.Contains(out.String(), "co-organizer team SOCILAB is not a Team of the realm") || !strings.Contains(out.String(), "known_team_codes: WEBLAB") {
		t.Fatalf("unknown team: exit %d\n%s", code, out.String())
	}
	// An actor without the authority (mayImport, read from Keycloak) is
	// refused before anything is read or written.
	check := f.deps
	check.ActorCheck = func(context.Context, uuid.UUID) error { return errors.New("may not create YK's Events") }
	options, _ = parseInstagramImportFlags([]string{"-plan", f.plan, "-media", f.dir, "-actor", f.actor.String(), "-apply"}, &bytes.Buffer{})
	out.Reset()
	if code := instagramImportCommand(context.Background(), options, &out, check); code != 2 || !strings.Contains(out.String(), "actor: may not") {
		t.Fatalf("actor without authority: exit %d\n%s", code, out.String())
	}
	options, _ = parseInstagramImportFlags([]string{"-plan", f.plan, "-media", f.dir, "-actor", uuid.NewString(), "-apply"}, &bytes.Buffer{})
	out.Reset()
	if code := instagramImportCommand(context.Background(), options, &out, f.deps); code != 2 || !strings.Contains(out.String(), "actor:") {
		t.Fatalf("unknown actor: exit %d\n%s", code, out.String())
	}
	if n := f.count(t, `SELECT count(*) FROM events`); n != 0 {
		t.Fatalf("refused runs wrote %d Events", n)
	}
	// -skip-co-organizers: the teams are still checked, none is written.
	skip := f.run(t, 0, "-skip-co-organizers", "-apply")
	if line(t, skip, "co_organizers") != "off (-skip-co-organizers)" || line(t, skip, "co_organizer_teams_left_out") != "1" {
		t.Fatalf("skip:\n%s", skip)
	}
	if n := f.count(t, `SELECT count(*) FROM event_co_organizers`); n != 0 {
		t.Fatalf("%d co-organizer rows with -skip-co-organizers", n)
	}
}
