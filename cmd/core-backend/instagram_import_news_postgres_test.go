package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/instagramimport"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// memoryInscribed is inscribed's news collection in memory, as the
// publisher uses it: a PUT without a version creates the record (in the
// order inscribed lists them by createdAt), one with the record's version
// replaces it.
type memoryInscribed struct {
	mu    sync.Mutex
	items map[string]*news.InscribedItem
	order []string
	// fail: the next PUTs answer 503 and write nothing.
	fail int
}

func (m *memoryInscribed) Get(_ context.Context, slug string) (news.InscribedItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[slug]; ok {
		return *it, nil
	}
	return news.InscribedItem{}, &news.InscribedError{Status: 404, Class: news.FailNotFound}
}

func (m *memoryInscribed) Put(_ context.Context, slug string, data []byte, version *int64) (news.InscribedItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail > 0 {
		m.fail--
		return news.InscribedItem{}, &news.InscribedError{Status: 503, Class: news.FailServer}
	}
	it, ok := m.items[slug]
	switch {
	case !ok && version == nil:
		it = &news.InscribedItem{Slug: slug}
		m.items[slug] = it
		m.order = append(m.order, slug)
	case !ok || version == nil || *version != it.Version:
		return news.InscribedItem{}, &news.InscribedError{Status: 409, Class: news.FailConflict}
	}
	it.Data, it.Version = append([]byte(nil), data...), it.Version+1
	return *it, nil
}

func (m *memoryInscribed) Archive(context.Context, string, int64) (news.InscribedItem, error) {
	return news.InscribedItem{}, &news.InscribedError{Status: 500, Class: news.FailServer}
}

func (m *memoryInscribed) Restore(context.Context, string, int64) (news.InscribedItem, error) {
	return news.InscribedItem{}, &news.InscribedError{Status: 500, Class: news.FailServer}
}

func (m *memoryInscribed) List(context.Context, bool, int, int) (news.InscribedPage, error) {
	return news.InscribedPage{}, nil
}

type newsImportFixture struct {
	pool      *pgxpool.Pool
	yk        uuid.UUID
	member    uuid.UUID
	dir       string
	plan      string
	sha       string
	ids       []uuid.UUID // the News rows by key 1.. (index 0: key 1)
	uploads   *failingUploads
	inscribed *memoryInscribed
	options   news.Options
	deps      instagramNewsDeps
}

// newNewsImportFixture writes a package of five News (synthetic: no real
// person or post) and wires the command to a real database, a realm in
// memory (YK, the Team WEBLAB), a bucket in memory and inscribed in
// memory, with core's News service as the server makes it.
func newNewsImportFixture(t *testing.T) *newsImportFixture {
	t.Helper()
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	f := &newsImportFixture{pool: pool, yk: uuid.New(), member: uuid.New(), dir: t.TempDir(),
		inscribed: &memoryInscribed{items: map[string]*news.InscribedItem{}}}
	dir := identity.NewMemory()
	groups := map[string]string{}
	for _, path := range []string{"/UYELER", "/UYELER/YK", "/UYELER/ARGE", "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/LIDERLER"} {
		id := uuid.NewString()
		groups[path] = id
		dir.PutGroup(identity.Group{ID: id, Name: path[strings.LastIndex(path, "/")+1:], Path: path})
	}
	users := user.NewPostgresStore(pool)
	for id, path := range map[uuid.UUID]string{f.yk: "/UYELER/YK", f.member: "/UYELER/ARGE/WEBLAB"} {
		email := id.String()[:8] + "@example.test"
		dir.PutUser(identity.Person{ID: id, Email: email, Username: "u-" + id.String()[:8]})
		if _, _, err := users.Upsert(ctx, user.User{ID: id, Email: email, Username: "u-" + id.String()[:8]}); err != nil {
			t.Fatal(err)
		}
		if err := dir.AddMember(ctx, groups[path], id); err != nil {
			t.Fatal(err)
		}
	}

	shade := uint8(0)
	image := func(key, nn, kind string, extra map[string]any) map[string]any {
		shade += 30
		data := testImage(t, kind, shade)
		file := "medya/" + key[:16] + "/" + nn + "." + map[string]string{"png": "png", "jpg": "jpg"}[kind]
		if err := os.MkdirAll(filepath.Join(f.dir, filepath.Dir(file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, file), data, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		out := map[string]any{"file": file, "sha256": hex.EncodeToString(sum[:]), "bytes": len(data),
			"contentType": map[string]string{"png": "image/png", "jpg": "image/jpeg"}[kind], "alt": "", "personFocus": false,
			"consentConfirmed": false}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	key := func(n int) string {
		sum := sha256.Sum256([]byte{byte(n), 'n'})
		return hex.EncodeToString(sum[:])
	}
	row := func(n int, kind, publish string, expires any, teams []any, cover any, gallery []any) map[string]any {
		k := key(n)
		f.ids = append(f.ids, instagramimport.NewsID(k))
		return map[string]any{
			"id": instagramimport.NewsID(k).String(), "key": k, "sourceKeys": []any{k}, "postedAt": publish, "kind": kind,
			"ownerTeam": "", "publishAt": publish, "expiresAt": expires, "title": "Örnek Başlık " + string(rune('A'+n)),
			"summary": "Örnek özet", "body": "<p>Örnek gövde @ornek_kisi</p>", "tags": []any{"weblab"}, "relatedTeams": teams,
			"partners": []any{}, "surfaces": []any{"ana-site", "uygulama"}, "cover": cover, "gallery": gallery,
		}
	}
	alt := map[string]any{"alt": "Sahnede konuşan bir kişi"}
	k := func(n int) string { return key(n) }
	plan := map[string]any{
		"format": instagramimport.Format, "version": instagramimport.Version, "createdAt": "2026-12-04T08:00:00Z",
		"idNamespace": map[string]any{"url": instagramimport.NamespaceURL, "uuid": instagramimport.Namespace.String()},
		"events":      []any{},
		"news": []any{
			// Not in the posts' order: the import puts them in it.
			row(1, "haber", "2026-06-03T15:00:40Z", nil, []any{"WEBLAB"}, image(k(1), "01", "jpg", alt),
				[]any{image(k(1), "02", "png", map[string]any{"alt": "Sahnede bir ödül töreni"}),
					image(k(1), "03", "jpg", map[string]any{"personFocus": true})}),
			// A duyuru whose end passed long ago, and one with no end.
			row(2, "duyuru", "2025-12-22T15:29:15Z", "2025-12-29T20:59:00Z", []any{"WEBLAB", "SKYDAYS"}, image(k(2), "01", "jpg", alt), []any{}),
			row(3, "duyuru", "2026-03-20T18:19:46Z", nil, []any{}, image(k(3), "01", "png", alt), []any{}),
			// A cover without its alternative text: left out, reported.
			row(4, "haber", "2026-07-03T11:50:14Z", nil, []any{}, image(k(4), "01", "jpg", nil), []any{}),
			// A duyuru still running, without a cover.
			row(5, "duyuru", "2026-12-02T09:28:06Z", "2026-12-31T20:59:00Z", []any{}, nil, []any{}),
		},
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

	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	az := authz.NewAuthorizer(policy)
	delegation := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	mediaStore := media.NewPostgresStore(pool)
	newsStore := news.NewPostgresStore(pool)
	f.options = news.Options{Mode: news.ModeOn, Store: newsStore, Dir: delegation, Authz: az,
		Events: event.NewPostgresStore(pool), Seasons: season.NewPostgresStore(pool), Surfaces: surfaces,
		Media:  news.MediaLookup{Media: mediaStore, Linked: newsStore, Addresses: media.Addresses{Base: "https://cdn.example"}},
		Outbox: news.PostgresOutbox{}, Inscribed: f.inscribed, Logf: t.Logf}
	svc, err := news.NewService(f.options)
	if err != nil {
		t.Fatal(err)
	}
	mediaSvc := media.NewServiceWithOptions(mediaStore, media.NewMemoryBlob(), operatorAuthorizer{az}, "https://cdn.example",
		media.ServiceOptions{})
	f.uploads = &failingUploads{MediaUploader: mediaSvc}
	people := identity.NewServiceWithOptions(dir, users, az, identity.Options{})
	clock := time.Now()
	f.deps = instagramNewsDeps{
		Users: users, Principal: people.PrincipalFor, News: svc, Uploads: f.uploads,
		TeamID: func(_ context.Context, code string) (uuid.UUID, bool, error) {
			if strings.EqualFold(code, "WEBLAB") {
				return uuid.MustParse(groups["/UYELER/ARGE/WEBLAB"]), true, nil
			}
			return uuid.Nil, false, nil
		},
		Now: time.Now,
		Pacer: &instagramimport.Pacer{Limit: 90, Window: 10 * time.Minute, Now: func() time.Time { return clock },
			Sleep: func(context.Context, time.Duration) error { return nil }},
		Sleep: func(context.Context, time.Duration) error { return nil }, Wait: time.Second, Poll: time.Millisecond,
	}
	return f
}

func (f *newsImportFixture) run(t *testing.T, want int, actor string, extra ...string) string {
	t.Helper()
	args := append([]string{"-plan", f.plan, "-media", f.dir, "-actor", actor, "-expect-sha256", f.sha, "-part", "news"}, extra...)
	options, ok := parseInstagramImportFlags(args, &bytes.Buffer{})
	if !ok {
		t.Fatalf("flags %v refused", args)
	}
	var out bytes.Buffer
	if code := instagramNewsCommand(context.Background(), options, &out, f.deps); code != want {
		t.Fatalf("%v: exit %d, want %d\n%s", extra, code, want, out.String())
	}
	// Counts and ids only: no title, text, name or address.
	for _, text := range []string{"Örnek", "ornek_kisi", "Sahnede", "example.test"} {
		if strings.Contains(out.String(), text) {
			t.Fatalf("%v printed %q:\n%s", extra, text, out.String())
		}
	}
	return out.String()
}

func (f *newsImportFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The News import end to end against a real database: the dry run writes
// nothing; -apply cut off by a failing upload stops after the News before
// it, live in inscribed; the next -apply goes on, the oldest first, each
// in inscribed before the next; a third writes nothing. The News are YK's
// approval, live with the post's date, a duyuru's end kept (passed or
// not, or none) and never taken off by the scheduler; their audit rows say
// import; nobody is told and nothing is mailed.
func TestInstagramNewsImportCommand(t *testing.T) {
	f := newNewsImportFixture(t)
	ctx := context.Background()
	yk := f.yk.String()

	dry := f.run(t, 0, yk)
	for k, v := range map[string]string{
		"plan_sha256": f.sha, "actor": yk, "actor_rights": "news:manage news:approve", "news_workflow": "on", "publisher": "on",
		"news_plan": "5", "news_skipped": "1", "news_create": "4", "news_create_kinds": "haber 1, duyuru 3", "news_done": "0",
		"images": "4", "images_withheld_no_consent": "1", "related_teams": "2", "related_teams_unknown_left_out": "1",
		"related_team_codes_unknown": "SKYDAYS", "news_out_of_order": "0", "package_images": "4", "result": "dry run",
	} {
		if got := line(t, dry, k); got != v {
			t.Errorf("dry run %s: %q, want %q", k, got, v)
		}
	}
	if !strings.Contains(dry, "news_skipped_row "+f.ids[3].String()+": the cover has no alternative text") {
		t.Errorf("the skipped row is not reported:\n%s", dry)
	}
	if n := f.count(t, `SELECT count(*) FROM news`) + f.count(t, `SELECT count(*) FROM media`); n != 0 {
		t.Fatalf("the dry run wrote %d rows", n)
	}

	// A person without news:manage and news:approve imports nothing.
	if out := f.run(t, 2, f.member.String()); !strings.Contains(out, "needs news:manage and news:approve") {
		t.Fatalf("member:\n%s", out)
	}

	// The second upload fails: the oldest News (key 2, cover only) is in
	// core and in inscribed; the next (key 3) has no News yet.
	f.uploads.failAt = 2
	stopped := f.run(t, 1, yk, "-apply")
	if !strings.Contains(stopped, "stopped: news "+f.ids[2].String()+": cover") || line(t, stopped, "news_published") != "1" {
		t.Fatalf("stopped run:\n%s", stopped)
	}
	if again := f.run(t, 0, yk); line(t, again, "news_create") != "3" || line(t, again, "news_done") != "1" ||
		line(t, again, "news_out_of_order") != "0" {
		t.Fatalf("dry run after the cut:\n%s", again)
	}
	applied := f.run(t, 0, yk, "-apply")
	for k, v := range map[string]string{"news_create": "3", "news_done": "1", "news_published": "3", "images_uploaded": "3",
		"result": "applied"} {
		if got := line(t, applied, k); got != v {
			t.Errorf("apply %s: %q, want %q", k, got, v)
		}
	}
	second := f.run(t, 0, yk, "-apply")
	for k, v := range map[string]string{"news_create": "0", "news_finish": "0", "news_waiting_inscribed": "0", "news_done": "4",
		"news_published": "0", "images_uploaded": "0"} {
		if got := line(t, second, k); got != v {
			t.Errorf("second apply %s: %q, want %q", k, got, v)
		}
	}

	// The gallery photo keeps its alternative text.
	for _, slug := range f.inscribed.order {
		var data map[string]any
		if err := json.Unmarshal(f.inscribed.items[slug].Data, &data); err != nil {
			t.Fatal(err)
		}
		if data["coreId"] != f.ids[0].String() {
			continue
		}
		gallery, _ := data["gallery"].([]any)
		if len(gallery) != 1 || gallery[0].(map[string]any)["alt"] != "Sahnede bir ödül töreni" {
			t.Errorf("gallery %v", data["gallery"])
		}
	}

	// inscribed got them the oldest first, with the post's date and a
	// duyuru's end as the post said it.
	want := []struct {
		id      uuid.UUID
		publish string
		expires string
		teams   int
	}{
		{f.ids[1], "2025-12-22T15:29:15Z", "2025-12-29T20:59:00Z", 1},
		{f.ids[2], "2026-03-20T18:19:46Z", "", 0},
		{f.ids[0], "2026-06-03T15:00:40Z", "", 1},
		{f.ids[4], "2026-12-02T09:28:06Z", "2026-12-31T20:59:00Z", 0},
	}
	if len(f.inscribed.order) != len(want) {
		t.Fatalf("inscribed has %d records, want %d", len(f.inscribed.order), len(want))
	}
	for i, w := range want {
		var data map[string]any
		if err := json.Unmarshal(f.inscribed.items[f.inscribed.order[i]].Data, &data); err != nil {
			t.Fatal(err)
		}
		expires, _ := data["expiresAt"].(string)
		teams, _ := data["relatedTeams"].([]any)
		if data["coreId"] != w.id.String() || data["publishedAt"] != w.publish || expires != w.expires || len(teams) != w.teams {
			t.Errorf("inscribed record %d: coreId %v publishedAt %v expiresAt %v relatedTeams %v", i, data["coreId"],
				data["publishedAt"], data["expiresAt"], data["relatedTeams"])
		}
		if (w.id == f.ids[4]) == (data["heroImage"] != nil) {
			t.Errorf("record %d: heroImage %v", i, data["heroImage"])
		}
	}

	// core: live, the club's, source import; the scheduler takes none off,
	// a year on too.
	if n := f.count(t, `SELECT count(*) FROM news WHERE source = 'import' AND live_version_id IS NOT NULL
		AND owner_team_group_id IS NULL AND expired_at IS NULL AND inscribed_state = 'live'`); n != 4 {
		t.Fatalf("%d News live from the import, want 4", n)
	}
	later := f.options
	later.Now = func() time.Time { return time.Now().AddDate(1, 0, 0) }
	scheduler, err := news.NewService(later)
	if err != nil {
		t.Fatal(err)
	}
	report, err := scheduler.Pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.Expired != 0 || f.count(t, `SELECT count(*) FROM news WHERE expired_at IS NOT NULL`) != 0 {
		t.Fatalf("the scheduler took imported News off: %v", report)
	}

	// The audit record: created on the import's basis with the plan named,
	// then submitted and self-approved by the YK member, all source import.
	rows, err := f.pool.Query(ctx, `SELECT kind, source, COALESCE(actor_basis, ''), self_approved, COALESCE(note, ''),
		actor_id = $2 FROM news_events WHERE news_id = $1 AND kind IN ('created', 'submitted', 'approved', 'published')
		ORDER BY occurred_at, kind`, f.ids[0], f.yk)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var kind, source, basis, note string
		var self, byYK bool
		if err := rows.Scan(&kind, &source, &basis, &self, &note, &byYK); err != nil {
			t.Fatal(err)
		}
		if source != news.SourceImport || !byYK {
			t.Errorf("%s row: source %s, by the YK member %v", kind, source, byYK)
		}
		if kind != "published" && !strings.Contains(note, f.sha) {
			t.Errorf("%s row's note does not name the plan", kind)
		}
		got[kind] = basis
		if kind == "approved" && !self {
			t.Error("the approval is not marked self-approved")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got["created"] != news.BasisImport || got["submitted"] != news.BasisManager || got["approved"] != news.BasisApprover {
		t.Fatalf("audit bases %v", got)
	}
	// Nobody is told, nothing is mailed.
	if n := f.count(t, `SELECT count(*) FROM news_notices`); n != 0 {
		t.Fatalf("%d notices queued", n)
	}
	// The images once each: the cut-off run's cover was not uploaded twice.
	if n := f.count(t, `SELECT count(*) FROM media WHERE uploaded_by = $1 AND purpose = 'news_image'`, f.yk); n != 4 {
		t.Fatalf("news_image rows %d, want 4", n)
	}

	// A News YK unpublished since is left as it is: never waited for in
	// inscribed, named as left out.
	svc := f.deps.News.(*news.Service)
	p, err := f.deps.Principal(ctx, f.yk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Unpublish(ctx, p, f.ids[2], nil, news.OffInput{}); err != nil {
		t.Fatal(err)
	}
	off := f.run(t, 0, yk, "-apply")
	if line(t, off, "news_unpublished") != "1" || line(t, off, "news_done") != "3" || line(t, off, "news_published") != "0" ||
		!strings.Contains(off, "news_left_out_row "+f.ids[2].String()+": unpublished") {
		t.Fatalf("after unpublishing:\n%s", off)
	}
}

// passFails is the News service whose publisher pass always fails after it
// ran: another News's job failing, as the pass's joined error says.
type passFails struct{ instagramNewsService }

func (p passFails) PublishPass(ctx context.Context) (news.PublisherReport, error) {
	r, _ := p.instagramNewsService.PublishPass(ctx)
	return r, errors.New("job of another News: inscribed: 500 server")
}

// A row core refuses stops the plan before anything is written (exit 2:
// the same run would be refused again). Another News's failing job does
// not stop the import.
func TestInstagramNewsImportRefusedAndUnrelatedFailures(t *testing.T) {
	f := newNewsImportFixture(t)
	yk := f.yk.String()
	plan, err := os.ReadFile(f.plan)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(plan, &p); err != nil {
		t.Fatal(err)
	}
	p["news"].([]any)[0].(map[string]any)["surfaces"] = []any{"olmayan-yuzey"}
	edited, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.plan, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(edited)
	original := f.sha
	f.sha = hex.EncodeToString(sum[:])
	if out := f.run(t, 2, yk); !strings.Contains(out, "news_surface_not_allowed") {
		t.Fatalf("refused row:\n%s", out)
	}
	if err := os.WriteFile(f.plan, plan, 0o600); err != nil {
		t.Fatal(err)
	}
	f.sha = original
	f.deps.News = passFails{f.deps.News}
	if out := f.run(t, 0, yk, "-apply"); line(t, out, "news_published") != "4" {
		t.Fatalf("apply with another News's job failing:\n%s", out)
	}
}

// A News whose publication fails stops the run, live in core and not in
// inscribed: the next run waits for it before the next News. An id taken
// by a News that was not imported stops the plan.
func TestInstagramNewsImportWaitsForInscribed(t *testing.T) {
	f := newNewsImportFixture(t)
	ctx := context.Background()
	yk := f.yk.String()
	f.inscribed.fail = 1
	stopped := f.run(t, 1, yk, "-apply")
	if !strings.Contains(stopped, "stopped: news "+f.ids[1].String()+": not in inscribed after 1s: its publication failed 1 times (server)") {
		t.Fatalf("stopped run:\n%s", stopped)
	}
	if dry := f.run(t, 0, yk); line(t, dry, "news_waiting_inscribed") != "1" || line(t, dry, "news_create") != "3" {
		t.Fatalf("dry run after the failure:\n%s", dry)
	}
	// The publisher's retry is due.
	if _, err := f.pool.Exec(ctx, `UPDATE news_publications SET next_attempt_at = now() - interval '1 second' WHERE state = 'pending'`); err != nil {
		t.Fatal(err)
	}
	applied := f.run(t, 0, yk, "-apply")
	if line(t, applied, "news_published") != "4" || line(t, applied, "news_waiting_inscribed") != "1" {
		t.Fatalf("apply:\n%s", applied)
	}
	var first map[string]any
	if err := json.Unmarshal(f.inscribed.items[f.inscribed.order[0]].Data, &first); err != nil {
		t.Fatal(err)
	}
	if first["coreId"] != f.ids[1].String() {
		t.Fatalf("inscribed's first record is %v, want the oldest News", first["coreId"])
	}

	g := newNewsImportFixture(t)
	if _, err := g.pool.Exec(ctx, `INSERT INTO news (id, kind, source, created_by, created_at, updated_at)
		VALUES ($1, 'duyuru', 'panel', $2, now(), now())`, g.ids[2], g.yk); err != nil {
		t.Fatal(err)
	}
	if out := g.run(t, 2, g.yk.String()); !strings.Contains(out, "names a News that was not imported") {
		t.Fatalf("taken id:\n%s", out)
	}
}
