package httpx_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// generalLog collects what the process logs, as main wires it, at debug.
type generalLog struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (l *generalLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

func (l *generalLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.String()
}

func captureGeneralLog(t *testing.T) *generalLog {
	t.Helper()
	out := &generalLog{}
	general, writer, flags, prefix := slog.Default(), log.Writer(), log.Flags(), log.Prefix()
	t.Cleanup(func() {
		slog.SetDefault(general)
		log.SetOutput(writer)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	})
	handler := obs.NewLogHandler(out, obs.LogOptions{Service: "core-backend", Level: slog.LevelDebug})
	slog.SetDefault(slog.New(handler))
	obslog.Install(handler)
	return out
}

// echoingNotify is SkyNotify refusing a notification with the request's own
// body in its message.
type echoingNotify struct{ body []byte }

func (n *echoingNotify) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	n.body = body
	echo, err := json.Marshal(map[string]string{"code": "notification.invalid", "message": string(body)})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(echo)), Request: req}, nil
}

// The panel saves an answer, twice with a revision or a body that is refused,
// and the queue sends it. The text stays in the report: no other table, no
// line of the general log at debug and no metric has it.
func TestProblemReportAnswerStaysInTheReport(t *testing.T) {
	const secret = "text-that-stays-in-the-report"
	out := captureGeneralLog(t)
	personal, s := reportDeps(t)
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	dir := identity.NewMemory()
	dir.PutUser(identity.Person{ID: s.admin, Email: "admin@example.test"})
	groups := map[string]identity.Group{}
	const owner = "/UYELER/ARGE/MOBILAB"
	for _, path := range []string{"/ADMIN", "/UYELER", "/UYELER/ARGE", owner} {
		groups[path] = identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		dir.PutGroup(groups[path])
	}
	if err := dir.AddMember(t.Context(), groups["/ADMIN"].ID, s.admin); err != nil {
		t.Fatal(err)
	}
	apps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, person := range []uuid.UUID{s.member, s.admin} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,$2,'Ada','A')`, person, person.String()+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO problem_reports(id,reporter_id,team_group_id,app,kind,description,updated_at)
		VALUES ($1,$2,$3,'skyapp','bug','Etkinlikler sekmesi boş kalıyor.','2026-12-19T20:50:00.123456Z')`, s.row.ID, s.member, groups[owner].ID); err != nil {
		t.Fatal(err)
	}
	store := problemreport.NewPostgresStore(pool)
	policy := authz.DefaultPolicy()
	d := memoryDepsOver(dir, identity.Options{})
	d.ParseToken, d.AccountAccessGate = personal.ParseToken, personal.AccountAccessGate
	d.ProblemReports = problemreport.NewService(store, apps)
	d.ProblemReportTeams = problemreport.NewTeamService(store, problemreport.NewAuthorizer(apps, d.Identity,
		identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{}), policy))
	d.Observability = obs.NewHTTP(obs.HTTPOptions{})
	app := httpx.New(d)
	gauges := outbox.NewGauges(pool, outbox.Delays{})
	check := func(step string) {
		t.Helper()
		if tables := testpostgres.TablesHolding(t, pool, secret); !slices.Equal(tables, []string{"problem_reports"}) {
			t.Errorf("%s: tables with the text: %v", step, tables)
		}
		if err := gauges.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(gauges.Prometheus()+d.Observability.Prometheus(), secret) {
			t.Errorf("%s: a metric has the text", step)
		}
		if strings.Contains(out.String(), secret) {
			t.Errorf("%s: the log has the text", step)
		}
	}

	id, answer := s.row.ID.String(), `{`+reportRevision+`,"answer":"`+secret+`"`
	if body := patchReport(t, app, "admin", id, "application/json", answer+`}`, 200); !strings.Contains(string(body), secret) {
		t.Fatalf("the answer was not saved: %s", body)
	}
	patchReport(t, app, "admin", id, "application/json", answer+`}`, 409)
	patchReport(t, app, "admin", id, "application/json", answer+`,"note":"`+secret+`"}`, 400)
	if lines := out.String(); strings.Count(lines, `"route":"/v1/problem-reports/:id"`) != 3 {
		t.Fatalf("the log misses the panel's requests:\n%s", lines)
	}
	check("saved")

	notify := &echoingNotify{}
	mailer, err := problemreport.NewAnswerMailer(store, &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test"),
		HTTP: &http.Client{Transport: obs.Transport(notify)}}, apps.ProblemReportAppKeys())
	if err != nil {
		t.Fatal(err)
	}
	worker := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(pool), map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindProblemAnswered: mailer}, log.Printf)
	if n, err := worker.Pass(t.Context(), mailoutbox.Batch); err != nil || n != 1 || !bytes.Contains(notify.body, []byte(secret)) {
		t.Fatalf("the answer was not sent: %d %v", n, err)
	}
	if !strings.Contains(out.String(), "SkyNotify refused it (skynotify_400)") {
		t.Fatal("the log misses the refusal")
	}
	check("refused")
}
