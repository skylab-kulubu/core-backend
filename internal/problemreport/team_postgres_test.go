package problemreport

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

func TestPostgresProblemReportTeamReads(t *testing.T) {
	ctx := t.Context()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	person, team, other := uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,$2,'Ada','A')`, person, person.String()+"@example.test"); err != nil {
		t.Fatal(err)
	}
	st := NewPostgresStore(pool)
	// A Team member sees only the current owner's reports.
	reader := authz.Principal{ID: uuid.NewString()}
	dir := &reportDirectory{current: reader, member: true}
	apps := owners{"skyapp": team, "other": other}
	s := NewTeamService(st, NewAuthorizer(apps, dir, dir, authz.DefaultPolicy()))

	// Equal creation timestamps must not skip a report. A newer closed
	// report still follows both open reports. Neither crossed pair belongs.
	ids := []uuid.UUID{
		uuid.MustParse("00000000-0000-4000-8000-000000000002"),
		uuid.MustParse("00000000-0000-4000-8000-000000000001"),
		uuid.New(),
	}
	full := strings.Repeat("📱", 170)
	for _, item := range []struct {
		id, team    uuid.UUID
		app, status string
	}{
		{ids[0], team, "skyapp", "open"},
		{ids[1], team, "skyapp", "open"},
		{ids[2], team, "skyapp", "closed"},
		{uuid.New(), other, "skyapp", "open"},
		{uuid.New(), team, "other", "open"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO problem_reports
	(id,reporter_id,app,team_group_id,kind,description,status,app_version,platform,device,answer,created_at)
	VALUES ($1,$2,$3,$4,'bug',$5,$6,'1','ios','private device','private answer',
	'2026-12-15T12:00:00.123456Z'::timestamptz+CASE WHEN $6='closed' THEN interval '1 day' ELSE interval '0 days' END)`,
			item.id, person, item.app, item.team, full, item.status); err != nil {
			t.Fatal(err)
		}
	}
	q := TeamQuery{App: "skyapp", Limit: 1}
	for i, id := range ids {
		page, err := s.List(ctx, reader, q)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != id || (page.NextCursor == "") != (i == len(ids)-1) {
			t.Fatalf("page %d: %+v %v", i, page, err)
		}
		b, _ := json.Marshal(page)
		if utf8.RuneCountInString(page.Items[0].Preview) != 160 || strings.Contains(string(b), "private") || strings.Contains(string(b), person.String()) {
			t.Fatal("list exposed more than the preview")
		}
		q.Cursor = page.NextCursor
	}
	page, err := s.List(ctx, reader, TeamQuery{App: "skyapp", Status: "closed"})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != ids[2] {
		t.Fatal("status filter")
	}
	rows, err := st.teamList(ctx, teamFilter{scopes: []teamScope{{app: "skyapp", team: team}, {app: "other", team: other}}, limit: 20})
	if err != nil || len(rows) != 3 {
		t.Fatal("app and owner were not paired")
	}
	// DK reads every owner's reports of the app, not another app's.
	dk := authz.Principal{ID: reader.ID, Groups: []string{"/DK"}}
	dir.current = dk
	page, err = s.List(ctx, dk, TeamQuery{App: "skyapp", Limit: 20})
	if err != nil || len(page.Items) != 4 {
		t.Fatalf("DK list: %+v %v", page, err)
	}
	for _, item := range page.Items {
		if item.App != "skyapp" {
			t.Fatal("DK list crossed apps")
		}
	}
	dir.current = reader
	d, err := s.Detail(ctx, reader, ids[0])
	if err != nil || d.Reporter == nil || d.Reporter.ID != person || d.Reporter.DisplayName != "Ada A" ||
		d.Description != full || d.Answer == nil || *d.Answer != "private answer" || d.Context.Device != "private device" {
		t.Fatalf("detail: %v", err)
	}
	// The final read must still match all three fields used in authorization.
	ref := reportRef{app: "skyapp", team: other, reporter: person}
	if _, err := st.teamDetail(ctx, ids[0], ref, true); err != ErrNotFound {
		t.Fatal("changed owner")
	}
	dir.current = authz.Principal{ID: person.String()}
	own, err := s.Detail(ctx, dir.current, ids[0])
	if err != nil || own.Reporter != nil || own.Description != full {
		t.Fatal("personal detail")
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET account_state='deletion_pending',deletion_requested_at=now() WHERE id=$1`, person); err != nil {
		t.Fatal(err)
	}
	dir.current = reader
	page, err = s.List(ctx, reader, TeamQuery{App: "skyapp"})
	if err != nil || len(page.Items) != 0 {
		t.Fatal("inactive reporter in list")
	}
	if _, err := s.Detail(ctx, reader, ids[0]); err != ErrNotFound {
		t.Fatal("inactive reporter in detail")
	}
}
