package problemreport

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

type teamReadStore struct {
	ref     reportRef
	items   []TeamSummary
	query   teamFilter
	details int
}

func (s *teamReadStore) teamList(_ context.Context, q teamFilter) ([]TeamSummary, error) {
	s.query = q
	return s.items, nil
}

func (s *teamReadStore) teamReference(_ context.Context, _ uuid.UUID) (reportRef, error) {
	return s.ref, nil
}

func (s *teamReadStore) teamDetail(_ context.Context, id uuid.UUID, ref reportRef, showReporter bool) (TeamDetail, error) {
	s.details++
	d := TeamDetail{Report: Report{ID: id, App: ref.app}}
	if showReporter {
		d.Reporter = &Reporter{ID: ref.reporter, DisplayName: "Ada A"}
	}
	return d, nil
}

func TestProblemReportTeamReads(t *testing.T) {
	ctx := t.Context()
	person, team, report := uuid.New(), uuid.New(), uuid.New()
	token := authz.Principal{ID: person.String(), Groups: []string{"/ADMIN"}}
	source := &reportDirectory{current: authz.Principal{ID: token.ID}}
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: team.String(), Name: "MOBILAB", Path: "/UYELER/ARGE/MOBILAB"})
	apps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := &teamReadStore{ref: reportRef{app: "skyapp", team: team, reporter: uuid.New()}}
	s := NewTeamService(st, NewAuthorizer(apps, source, source, authz.DefaultPolicy()))
	for _, tc := range []struct {
		group  string
		member bool
		want   Capabilities
	}{
		{"/UYELER/ARGE/MOBILAB/LIDERLER", true, Capabilities{Read: true, Manage: true}},
		{"/DK", true, Capabilities{Read: true}},
		{"/YK", false, Capabilities{Read: true, Manage: true}},
		{"/ADMIN", false, Capabilities{Read: true, Manage: true}},
		{"", false, Capabilities{}},
	} {
		source.current.Groups, source.member = []string{tc.group}, tc.member
		got, err := s.CapabilitiesFor(ctx, token)
		if err != nil || got != tc.want {
			t.Fatalf("capabilities: %+v, %v", got, err)
		}
		before := st.details
		list, listErr := s.List(ctx, token, TeamQuery{})
		d, detailErr := s.Detail(ctx, token, report)
		if !tc.want.Read {
			if listErr != ErrForbidden || detailErr != ErrForbidden || st.details != before {
				t.Fatal("stale token read a report")
			}
			continue
		}
		if listErr != nil || list.Items == nil || detailErr != nil || d.ID != report || d.Reporter == nil || d.Reporter.ID != st.ref.reporter {
			t.Fatalf("team read: %+v %v %v", d, listErr, detailErr)
		}
	}

	// Personal reads survive owner changes. They never grant panel fields.
	st.ref.reporter = person
	st.ref.team = uuid.New()
	d, err := s.Detail(ctx, token, report)
	encoded, _ := json.Marshal(d)
	if err != nil || d.ID != report || d.Reporter != nil || strings.Contains(string(encoded), "reporter") {
		t.Fatal("own view")
	}
	if _, err := s.List(ctx, token, TeamQuery{}); err != ErrForbidden {
		t.Fatal("own read opened panel")
	}
	// YK, ADMIN and DK keep reading a report whose app moved to another
	// Team. The new Team does not inherit it.
	st.ref.reporter = uuid.New()
	for _, group := range []string{"/ADMIN", "/YK", "/DK"} {
		source.current.Groups, source.member = []string{group}, false
		if d, err := s.Detail(ctx, token, report); err != nil || d.Reporter == nil {
			t.Fatalf("%s lost a report of an earlier owner: %v", group, err)
		}
	}
	source.current.Groups, source.member = []string{"/UYELER/ARGE/MOBILAB/LIDERLER"}, true
	if _, err := s.Detail(ctx, token, report); err != ErrForbidden {
		t.Fatal("new owner inherited old reports")
	}
	source.current.Groups, source.member = []string{"/ADMIN"}, false
	st.ref.app = "retired"
	if _, err := s.Detail(ctx, token, report); err != ErrForbidden {
		t.Fatal("unregistered stored app exposed to a non-reporter")
	}
	st.ref.reporter = person
	if own, err := s.Detail(ctx, token, report); err != nil || own.ID != report || own.Reporter != nil {
		t.Fatal("reporter lost their own report after the app was retired")
	}
	source.personErr = identity.ErrPrincipalUnavailable
	if _, err := s.Detail(ctx, token, report); err != ErrUnavailable {
		t.Fatal("directory failure")
	}
	if got, err := s.CapabilitiesFor(ctx, token); err != ErrUnavailable || got != (Capabilities{}) {
		t.Fatal("stale capabilities")
	}
}

type rotatingOwners struct {
	current, other uuid.UUID
	calls          int
}

func (a *rotatingOwners) ProblemReportAppKeys() []string { return []string{"skyapp", "other"} }
func (a *rotatingOwners) ProblemReportOwner(_ context.Context, app string) (uuid.UUID, error) {
	switch app {
	case "skyapp":
		a.calls++
		if a.calls == 1 {
			return a.current, nil
		}
		return a.other, nil
	case "other":
		return a.other, nil
	default:
		return uuid.Nil, nil
	}
}

type oneTeam uuid.UUID

func (team oneTeam) ProblemReportTeamAccess(_ context.Context, _, id uuid.UUID) (bool, error) {
	return uuid.UUID(team) == id, nil
}

func TestProblemReportTeamScope(t *testing.T) {
	ctx := t.Context()
	apps := &rotatingOwners{current: uuid.New(), other: uuid.New()}
	p := authz.Principal{ID: uuid.NewString()}
	source := &reportDirectory{current: p}
	st := &teamReadStore{}
	s := NewTeamService(st, NewAuthorizer(apps, source, oneTeam(apps.current), authz.DefaultPolicy()))
	if _, err := s.List(ctx, p, TeamQuery{}); err != nil || apps.calls != 1 || !slices.Equal(st.query.scopes, []teamScope{{app: "skyapp", team: apps.current}}) {
		t.Fatalf("authorized scope: %+v %v", st.query.scopes, err)
	}
	if _, err := s.List(ctx, p, TeamQuery{App: "skyapp"}); err != ErrForbidden {
		t.Fatal("reassigned owner kept access")
	}
	if _, err := s.List(ctx, p, TeamQuery{App: "unknown"}); err != ErrAppUnknown {
		t.Fatal("unknown app")
	}
	// YK, ADMIN and DK list every owner's reports of each app.
	for _, group := range []string{"/YK", "/ADMIN", "/DK"} {
		source.current.Groups = []string{group}
		want := []teamScope{{app: "skyapp", everyOwner: true}, {app: "other", everyOwner: true}}
		if _, err := s.List(ctx, p, TeamQuery{}); err != nil || !slices.Equal(st.query.scopes, want) {
			t.Fatalf("%s scope: %+v %v", group, st.query.scopes, err)
		}
	}
}

func TestProblemReportTeamListPaging(t *testing.T) {
	ctx := t.Context()
	p := authz.Principal{ID: uuid.NewString()}
	source := &reportDirectory{current: p, member: true}
	st := &teamReadStore{items: []TeamSummary{
		{ID: uuid.New(), Status: "open", CreatedAt: time.UnixMicro(1700000000123456)},
		{ID: uuid.New(), Status: "closed", CreatedAt: time.UnixMicro(1700000000123456)},
	}}
	s := NewTeamService(st, NewAuthorizer(owners{"skyapp": uuid.New()}, source, source, authz.DefaultPolicy()))
	q := TeamQuery{App: "skyapp", Limit: 1}
	page, err := s.List(ctx, p, q)
	if err != nil || len(page.Items) != 1 || page.NextCursor == "" || st.query.limit != 2 {
		t.Fatalf("page: %+v, %v", page, err)
	}
	q.Cursor = page.NextCursor
	st.items = st.items[1:]
	last, err := s.List(ctx, p, q)
	after := st.query.after
	if err != nil || len(last.Items) != 1 || last.NextCursor != "" || after == nil || after.status != "open" || !after.at.Equal(page.Items[0].CreatedAt) || after.id != page.Items[0].ID {
		t.Fatal("cursor did not continue from last visible item")
	}
	for _, invalid := range []TeamQuery{
		{Status: "snoozed"}, {Limit: -1}, {Limit: 101},
		{Cursor: "?"}, {Cursor: q.Cursor + "\n"}, {Cursor: q.Cursor, Status: "closed"},
	} {
		invalid.App = "skyapp"
		var bad *InvalidError
		if _, err := s.List(ctx, p, invalid); !errors.As(err, &bad) {
			t.Fatalf("invalid query: %+v, %v", invalid, err)
		}
	}
	source.member = false
	if _, err := s.List(ctx, p, q); err != ErrForbidden {
		t.Fatal("cursor retained access")
	}
}
