package identity

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const reportOwnerPath = "/UYELER/ARGE/MOBILAB"
const reportLeadersPath = reportOwnerPath + "/LIDERLER"

type reportLeaderDirectory struct {
	*Memory
	fail string
}

func (d *reportLeaderDirectory) AudienceMembers(ctx context.Context, id string) ([]AudiencePerson, error) {
	if d.fail == "members" {
		return nil, errors.New("sensitive directory detail")
	}
	people, err := d.Memory.AudienceMembers(ctx, id)
	// The same person may occur twice across two pages.
	return append(people, people...), err
}

func (d *reportLeaderDirectory) GroupsForUser(ctx context.Context, id uuid.UUID) ([]Group, error) {
	if d.fail == "groups" {
		return nil, errors.New("sensitive directory detail")
	}
	groups, err := d.Memory.GroupsForUser(ctx, id)
	if d.fail == "alias" {
		for i := range groups {
			groups[i].ID = uuid.NewString()
		}
	}
	return groups, err
}

type reportLeaderRealm struct {
	dir    *reportLeaderDirectory
	users  *user.MemoryStore
	groups map[string]Group
	source ProblemReportLeaderSource
}

func newReportLeaderRealm(t *testing.T) *reportLeaderRealm {
	t.Helper()
	dir := &reportLeaderDirectory{Memory: NewMemory()}
	r := &reportLeaderRealm{dir: dir, users: user.NewMemoryStore(), groups: map[string]Group{}}
	for _, path := range []string{"/YK", "/DK", "/ADMIN", "/UYELER", "/UYELER/ARGE", reportOwnerPath, reportLeadersPath,
		reportOwnerPath + "/KOORDINATORLER", reportOwnerPath + "/IOS", reportOwnerPath + "/IOS/LIDERLER",
		"/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/LIDERLER"} {
		g := Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		r.groups[path] = g
		dir.PutGroup(g)
	}
	apps, err := LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal("app register")
	}
	policy := authz.DefaultPolicy()
	r.source = ProblemReportLeaderSource{Apps: apps, Teams: NewTeamDelegation(policy, dir, dir, TeamDelegationOptions{}), People: NewService(dir, r.users, authz.NewAuthorizer(policy))}
	return r
}

func (r *reportLeaderRealm) add(t *testing.T, person Person, paths ...string) uuid.UUID {
	t.Helper()
	if person.ID == uuid.Nil {
		person.ID = uuid.New()
	}
	r.dir.PutUser(person)
	if _, _, err := r.users.Upsert(t.Context(), user.User{ID: person.ID, Email: person.ID.String() + "@example.test"}); err != nil {
		t.Fatal("test account")
	}
	for _, path := range paths {
		if err := r.dir.AddMember(t.Context(), r.groups[path].ID, person.ID); err != nil {
			t.Fatal("test membership")
		}
	}
	return person.ID
}

func (r *reportLeaderRealm) read(t *testing.T) ([]uuid.UUID, error) {
	t.Helper()
	return r.source.ProblemReportLeaderIDs(t.Context(), "skyapp", uuid.MustParse(r.groups[reportOwnerPath].ID))
}

func TestProblemReportLeaderIDs(t *testing.T) {
	r := newReportLeaderRealm(t)
	leader := r.add(t, Person{}, reportLeadersPath, "/UYELER/ARGE/WEBLAB/LIDERLER")
	for _, path := range []string{"/YK", "/DK", "/ADMIN", reportOwnerPath, reportOwnerPath + "/KOORDINATORLER",
		reportOwnerPath + "/IOS/LIDERLER", "/UYELER/ARGE/WEBLAB/LIDERLER"} {
		r.add(t, Person{}, path)
	}
	r.add(t, Person{ServiceAccount: true}, reportLeadersPath)
	r.add(t, Person{Username: "service-account-core"}, reportLeadersPath)
	disabled := r.add(t, Person{}, reportLeadersPath)
	if err := r.dir.DisableUser(t.Context(), disabled); err != nil {
		t.Fatal("disable")
	}
	missing := uuid.New()
	r.dir.PutUser(Person{ID: missing})
	if err := r.dir.AddMember(t.Context(), r.groups[reportLeadersPath].ID, missing); err != nil {
		t.Fatal("missing Core account")
	}
	for _, access := range []string{"leaders", "members", "invalid"} {
		g := r.groups[reportOwnerPath]
		g.Attributes = map[string]string{TeamAttrProblemReportAccess: access}
		r.dir.PutGroup(g)
		got, err := r.read(t)
		if err != nil || !slices.Equal(got, []uuid.UUID{leader}) {
			t.Fatal("only active direct leaders, each once")
		}
	}
	if err := r.dir.RemoveMember(t.Context(), r.groups[reportLeadersPath].ID, leader); err != nil {
		t.Fatal("remove")
	}
	next := r.add(t, Person{}, reportLeadersPath)
	if got, err := r.read(t); err != nil || !slices.Equal(got, []uuid.UUID{next}) {
		t.Fatal("stale leadership on retry")
	}
	for _, app := range []string{"skyapp", "retired"} {
		if got, err := r.source.ProblemReportLeaderIDs(t.Context(), app, uuid.MustParse(r.groups["/UYELER/ARGE/WEBLAB"].ID)); err != nil || len(got) != 0 {
			t.Fatal("unknown or reassigned app")
		}
	}
}

func TestProblemReportLeaderDirectory(t *testing.T) {
	r := newReportLeaderRealm(t)
	r.add(t, Person{}, reportLeadersPath)
	for _, failure := range []string{"members", "groups"} {
		r.dir.fail = failure
		got, err := r.read(t)
		if len(got) != 0 || err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal("directory failure must not become an empty successful read or expose details")
		}
	}
	r.dir.fail = "alias"
	if got, err := r.read(t); err != nil || len(got) != 0 {
		t.Fatal("same path with different group id")
	}
	r.dir.fail = ""
	if err := r.dir.DeleteGroup(t.Context(), r.groups[reportLeadersPath].ID); err != nil {
		t.Fatal("delete test group")
	}
	if got, err := r.read(t); err != nil || len(got) != 0 {
		t.Fatal("missing leader group must not select coordinators")
	}
}

func TestProblemReportLeaderHierarchy(t *testing.T) {
	for _, test := range []string{"wrong parent", "duplicate child", "missing role", "unconfigured"} {
		r := newReportLeaderRealm(t)
		r.add(t, Person{}, reportLeadersPath)
		switch test {
		case "wrong parent":
			r.dir.SetGroupParent(r.groups[reportLeadersPath].ID, r.groups["/UYELER/ARGE/WEBLAB"].ID)
		case "duplicate child":
			r.dir.PutGroup(Group{ID: uuid.NewString(), Name: "LIDERLER", Path: reportLeadersPath})
		case "missing role":
			r.source.Teams.policy.LeaderSubgroups = []string{"KOORDINATORLER"}
		case "unconfigured":
			r.source.People = nil
		}
		if got, err := r.read(t); err == nil || len(got) != 0 {
			t.Errorf("%s allowed an ambiguous read", test)
		}
	}
}

// The owner is read at its configured path: a Group with the same name
// elsewhere neither blocks the notice nor adds its own leaders.
func TestProblemReportLeadersIgnoreTheSameNameElsewhere(t *testing.T) {
	r := newReportLeaderRealm(t)
	leader := r.add(t, Person{}, reportLeadersPath)
	const elsewhere = "/UYELER/ARGE/WEBLAB/mobilab"
	for _, g := range []Group{{Name: "mobilab", Path: elsewhere}, {Name: "LIDERLER", Path: elsewhere + "/LIDERLER"}} {
		g.ID = uuid.NewString()
		r.dir.PutGroup(g)
		r.groups[g.Path] = g
	}
	r.add(t, Person{}, elsewhere+"/LIDERLER")
	if got, err := r.read(t); err != nil || !slices.Equal(got, []uuid.UUID{leader}) {
		t.Fatalf("leaders %v, %v", got, err)
	}
}
