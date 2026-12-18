package identity_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// namesTree is a realm like production's: the roots, two areas, teams, a
// Sub-team, a Leader group and a Group named before the rule.
func namesTree(t *testing.T) (*identity.Memory, *teamcode.MemoryLedger, identity.Service) {
	t.Helper()
	dir := identity.NewMemory()
	for _, g := range []identity.Group{
		{ID: "g-admin", Name: "ADMIN", Path: "/ADMIN"},
		{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"},
		{ID: "g-yk", Name: "YK", Path: "/UYELER/YK"},
		{ID: "g-baskan", Name: "BASKAN", Path: "/UYELER/YK/BASKAN"},
		{ID: "g-arge", Name: "ARGE", Path: "/UYELER/ARGE"},
		{ID: "g-orga", Name: "ORGANIZASYON", Path: "/UYELER/ORGANIZASYON"},
		{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
		{ID: "g-weblab-l", Name: "LIDERLER", Path: "/UYELER/ARGE/WEBLAB/LIDERLER"},
		{ID: "g-skysec", Name: "SKYSEC", Path: "/UYELER/ARGE/SKYSEC"},
		{ID: "g-algolab", Name: "ALGOLAB", Path: "/UYELER/ARGE/ALGOLAB"},
		{ID: "g-agc", Name: "AGC", Path: "/UYELER/ARGE/ALGOLAB/AGC"},
		{ID: "g-gecekodu", Name: "GECEKODU", Path: "/UYELER/ORGANIZASYON/GECEKODU"},
		{ID: "g-old", Name: "Eski Editörler", Path: "/UYELER/Eski Editörler"},
		{ID: "g-lower", Name: "artlab", Path: "/UYELER/ORGANIZASYON/artlab"},
		{ID: "g-blank", Name: " BLANK ", Path: "/UYELER/ORGANIZASYON/ BLANK "},
	} {
		dir.PutGroup(g)
	}
	ledger := teamcode.NewMemoryLedger()
	svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{TeamCodes: ledger})
	return dir, ledger, svc
}

func refusal(err error) string {
	var refused *teamcode.Error
	if errors.As(err, &refused) {
		return refused.Code
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return ""
}

// Every create passes the Team code rule, Privileged callers too. The
// attacks a Leader who may create Groups would try are among
// them: a Privileged name under a team, another team's code, a deleted
// team's code, a Leader group where none belongs.
func TestService_CreateGroupNameRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, parent, group string
		held                []string
		want                string
	}{
		{name: "a new team", parent: "g-arge", group: "NEWLAB"},
		{name: "a Sub-team", parent: "g-agc", group: "AGC-ALT"},
		{name: "a Group under a root", parent: "g-yk", group: "SEKRETER"},
		{name: "not a code", parent: "g-arge", group: "newlab", want: teamcode.InvalidName},
		{name: "a Turkish letter", parent: "g-arge", group: "ADMİN", want: teamcode.InvalidName},
		{name: "a path separator", parent: "g-arge", group: "AD/MIN", want: teamcode.InvalidName},
		{name: "one letter", parent: "g-arge", group: "A", want: teamcode.InvalidName},
		{name: "25 characters", parent: "g-arge", group: "ABCDEFGHIJKLMNOPQRSTUVWXY", want: teamcode.InvalidName},
		{name: "ADMIN under a team", parent: "g-weblab", group: "ADMIN", want: teamcode.ReservedName},
		{name: "YK under an area", parent: "g-arge", group: "YK", want: teamcode.ReservedName},
		{name: "DK under a Sub-team", parent: "g-agc", group: "DK", want: teamcode.ReservedName},
		{name: "LIDERLER under an area", parent: "g-arge", group: "LIDERLER", want: teamcode.ReservedName},
		{name: "LIDERLER under a root", parent: "g-yk", group: "LIDERLER", want: teamcode.ReservedName},
		{name: "a second LIDERLER", parent: "g-weblab", group: "LIDERLER", want: teamcode.NameTaken},
		{name: "a policy's Owner team", parent: "g-weblab", group: "GECEKODU", want: teamcode.ReservedName},
		{name: "UYELER again", parent: "g-arge", group: "UYELER", want: teamcode.ReservedName},
		{name: "another team's code", parent: "g-weblab", group: "SKYSEC", want: teamcode.NameTaken},
		{name: "another Sub-team's code", parent: "g-weblab", group: "AGC", want: teamcode.NameTaken},
		{name: "a root's subgroup's code", parent: "g-weblab", group: "BASKAN", want: teamcode.NameTaken},
		{name: "a code taken in another case", parent: "g-arge", group: "ARTLAB", want: teamcode.NameTaken},
		{name: "a code only a record holds", parent: "g-weblab", group: "AIRLAB", held: []string{"airlab"}, want: teamcode.NameTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, ledger, svc := namesTree(t)
			ledger.Hold(tc.held...)
			dir.Ops = nil
			created, err := svc.CreateGroup(context.Background(), privileged(), tc.parent, tc.group)
			if got := refusal(err); got != tc.want {
				t.Fatalf("CreateGroup(%s) = %+v, %v; want %q", tc.group, created, err, tc.want)
			}
			if tc.want != "" && slices.Contains(dir.Ops, "CreateGroup") {
				t.Fatalf("a refused name reached the directory: %v", dir.Ops)
			}
			if tc.want == "" && created.Name != tc.group {
				t.Fatalf("created %+v", created)
			}
		})
	}
}

// A root's name at a root, and a Leader group under a Team without one:
// the path alone must be free, so /UYELER/ADMIN is created beside /ADMIN.
func TestService_CreateGroupReservedNamesAtTheirPlace(t *testing.T) {
	t.Parallel()
	dir, _, svc := namesTree(t)
	ctx := context.Background()
	for _, tc := range []struct{ parent, name, path string }{
		{"g-uyeler", "ADMIN", "/UYELER/ADMIN"},
		{"", "YK", "/YK"},
		{"g-skysec", "LIDERLER", "/UYELER/ARGE/SKYSEC/LIDERLER"},
		{"g-agc", "KOORDINATORLER", "/UYELER/ARGE/ALGOLAB/AGC/KOORDINATORLER"},
	} {
		created, err := svc.CreateGroup(ctx, privileged(), tc.parent, tc.name)
		if err != nil || created.Path != tc.path {
			t.Fatalf("CreateGroup(%s, %s) = %+v, %v", tc.parent, tc.name, created, err)
		}
	}
	// A root that exists is taken.
	if _, err := svc.CreateGroup(ctx, privileged(), "", "ADMIN"); refusal(err) != teamcode.NameTaken {
		t.Fatalf("a second /ADMIN: %v", err)
	}
	_ = dir
}

func TestService_RenameGroupNameRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, group, to string
		held            []string
		want            string
	}{
		{name: "a new code", group: "g-weblab", to: "WEB"},
		{name: "under a root", group: "g-baskan", to: "BASKAN-YRD"},
		{name: "not a code", group: "g-weblab", to: "web", want: teamcode.InvalidName},
		{name: "ADMIN for a team", group: "g-weblab", to: "ADMIN", want: teamcode.ReservedName},
		{name: "a Sub-team to its team's LIDERLER", group: "g-agc", to: "LIDERLER"},
		{name: "a team with a Sub-team to LIDERLER", group: "g-algolab", to: "LIDERLER", want: teamcode.ReservedName},
		{name: "another team's code", group: "g-weblab", to: "SKYSEC", want: teamcode.NameTaken},
		{name: "a code a record holds", group: "g-weblab", to: "AIRLAB", held: []string{"AIRLAB"}, want: teamcode.NameTaken},
		{name: "a root", group: "g-yk", to: "YK-ESKI", want: teamcode.PrivilegedRoot},
		{name: "above the roots", group: "g-uyeler", to: "MEMBERS", want: teamcode.PrivilegedRoot},
		{name: "into a root", group: "g-orga", to: "DK", want: teamcode.PrivilegedRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, ledger, svc := namesTree(t)
			ledger.Hold(tc.held...)
			dir.Ops = nil
			before, err := dir.GetGroup(context.Background(), tc.group)
			if err != nil {
				t.Fatal(err)
			}
			_, err = svc.UpdateGroup(context.Background(), privileged(), tc.group, tc.to, nil)
			if got := refusal(err); got != tc.want {
				t.Fatalf("rename %s to %s: %v; want %q", before.Name, tc.to, err, tc.want)
			}
			after, _ := dir.GetGroup(context.Background(), tc.group)
			retired := ledger.Retired()
			if tc.want != "" {
				if after.Name != before.Name || len(retired) != 0 || slices.Contains(dir.Ops, "UpdateGroup") {
					t.Fatalf("a refused rename changed something: %+v, retired %v, ops %v", after, retired, dir.Ops)
				}
				return
			}
			if after.Name != tc.to {
				t.Fatalf("renamed %+v", after)
			}
			if _, ok := retired[before.Name]; !ok {
				t.Fatalf("the old code %s is not retired: %v", before.Name, retired)
			}
		})
	}
}

// What a rename keeps: the same name (blanks aside) is no rename, even for
// a name the rule would refuse today; a change of case keeps the code and
// retires nothing; a reserved name given up (a Leader group renamed) is not
// recorded as retired.
func TestService_RenameKeepsWhatIsNotANewCode(t *testing.T) {
	t.Parallel()
	dir, ledger, svc := namesTree(t)
	ctx := context.Background()
	updated, err := svc.UpdateGroup(ctx, privileged(), "g-old", " Eski Editörler ", map[string]string{"public_listing": "false"})
	if err != nil || updated.Name != "Eski Editörler" || updated.Attributes["public_listing"] != "false" {
		t.Fatalf("attribute change on an old name: %+v, %v", updated, err)
	}
	if _, err := svc.UpdateGroup(ctx, privileged(), "g-lower", "ARTLAB", nil); err != nil {
		t.Fatalf("change of case: %v", err)
	}
	if _, err := svc.UpdateGroup(ctx, privileged(), "g-weblab-l", "KOORDINATORLER", nil); err != nil {
		t.Fatalf("Leader group to KOORDINATORLER: %v", err)
	}
	if retired := ledger.Retired(); len(retired) != 0 {
		t.Fatalf("retired %v", retired)
	}
	// A Group renamed back to its retired code: the code is nobody's.
	if _, err := svc.UpdateGroup(ctx, privileged(), "g-skysec", "SKYSEC-X", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateGroup(ctx, privileged(), "g-skysec", "SKYSEC", nil); refusal(err) != teamcode.NameTaken {
		t.Fatalf("back to a retired code: %v", err)
	}
	_ = dir
}

// A rename on the Group's own route (PATCH, the panel's Settings) is
// refused while core's records name the old code, as a Team code change
// is: they would keep the old code and lose their Group. A Group that is no
// Team (under a Privileged root) is refused the same way. A change of case
// and the same name keep the code and are not asked; nothing names a code
// that renames freely.
func TestService_RenameRefusedWhileRecordsNameTheOldCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, group, to string
		kind, held      string
		records         []string
	}{
		{name: "a team an Event names", group: "g-weblab", to: "WEB", kind: teamcode.RecordEvent, held: "WEBLAB", records: []string{teamcode.RecordEvent}},
		{name: "a certificate in another case", group: "g-weblab", to: "WEB", kind: teamcode.RecordCertificate, held: "weblab", records: []string{teamcode.RecordCertificate}},
		{name: "a Sub-team a template binding names", group: "g-agc", to: "AGC-YENI", kind: teamcode.RecordTemplateBinding, held: "AGC", records: []string{teamcode.RecordTemplateBinding}},
		{name: "a Co-organizer team", group: "g-skysec", to: "SKYSEC-X", kind: teamcode.RecordEventCoOrganizer, held: "SKYSEC", records: []string{teamcode.RecordEventCoOrganizer}},
		{name: "a team's certificate font", group: "g-weblab", to: "WEB", kind: teamcode.RecordCertificateFont, held: "WEBLAB", records: []string{teamcode.RecordCertificateFont}},
		{name: "a name from before the rule, blanks around it", group: "g-blank", to: "BLANKLAB", kind: teamcode.RecordEvent, held: "BLANK", records: []string{teamcode.RecordEvent}},
		{name: "a Group under a Privileged root", group: "g-baskan", to: "BASKAN-YRD", kind: teamcode.RecordCertificateTemplate, held: "BASKAN", records: []string{teamcode.RecordCertificateTemplate}},
		{name: "a change of case", group: "g-lower", to: "ARTLAB", kind: teamcode.RecordEvent, held: "artlab"},
		{name: "the same name", group: "g-weblab", to: " WEBLAB ", kind: teamcode.RecordEvent, held: "WEBLAB"},
		{name: "another code named", group: "g-weblab", to: "WEB", kind: teamcode.RecordEvent, held: "SKYSEC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, ledger, svc := namesTree(t)
			ledger.HoldAs(tc.kind, tc.held)
			before, err := dir.GetGroup(context.Background(), tc.group)
			if err != nil {
				t.Fatal(err)
			}
			dir.Ops = nil
			_, err = svc.UpdateGroup(context.Background(), privileged(), tc.group, tc.to, nil)
			after, _ := dir.GetGroup(context.Background(), tc.group)
			if tc.records == nil {
				if err != nil {
					t.Fatalf("rename %s to %s: %v", before.Name, tc.to, err)
				}
				return
			}
			var structure *identity.TeamStructureError
			if !errors.As(err, &structure) || structure.Status != 409 || structure.Code != identity.CodeCodeInUse || !slices.Equal(structure.Records, tc.records) {
				t.Fatalf("rename %s to %s: %v; want code_in_use %v", before.Name, tc.to, err, tc.records)
			}
			if retired := ledger.Retired(); after.Name != before.Name || len(retired) != 0 || slices.Contains(dir.Ops, "UpdateGroup") {
				t.Fatalf("a refused rename changed something: %+v, retired %v, ops %v", after, retired, dir.Ops)
			}
		})
	}
}

// A name from before the rule, with blanks around it, is retired blanks
// aside on both renames (the Group's own and a Team code change): no Group
// gets the code again, however it is asked for.
func TestService_RenameRetiresTheOldCodeBlanksAside(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"PATCH", "PUT code"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			dir, ledger, svc := namesTree(t)
			ctx := context.Background()
			// The Team code route takes a Keycloak id only.
			id := uuid.NewString()
			dir.PutGroup(identity.Group{ID: id, Name: " BLANK ", Path: "/UYELER/ARGE/ BLANK "})
			var err error
			if route == "PATCH" {
				_, err = svc.UpdateGroup(ctx, privileged(), id, "BLANKLAB", nil)
			} else {
				_, err = svc.ChangeTeamCode(ctx, privileged(), id, "BLANKLAB")
			}
			if err != nil {
				t.Fatal(err)
			}
			if retired := ledger.Retired(); len(retired) != 1 || retired["BLANK"] != teamcode.ReasonRenamed {
				t.Fatalf("retired %q, want BLANK", retired)
			}
			if _, err := svc.CreateGroup(ctx, privileged(), "g-orga", "BLANK"); refusal(err) != teamcode.NameTaken {
				t.Fatalf("the retired code given again: %v", err)
			}
		})
	}
}

// renamedBeforeWrite is a directory where another rename lands between a
// write's read of the Group and its write: the rename that held the lock
// while an attribute write, which takes none, read the Group.
type renamedBeforeWrite struct {
	*identity.Memory
	once   sync.Once
	before func()
}

func (d *renamedBeforeWrite) UpdateGroup(ctx context.Context, g identity.Group) (identity.Group, error) {
	d.once.Do(d.before)
	return d.Memory.UpdateGroup(ctx, g)
}

// A write of attributes only (the Group's PATCH with its own name, a Team's
// settings) sends no name: a rename that landed since it read the Group
// stays, rather than being turned back to the name it read.
func TestService_AttributeWritesKeepARenameThatLandedMeanwhile(t *testing.T) {
	t.Parallel()
	members := identity.CompetitionManagersMembers
	for name, write := range map[string]func(identity.Service) error{
		"PATCH with its own name": func(svc identity.Service) error {
			_, err := svc.UpdateGroup(context.Background(), privileged(), "g-skysec", "SKYSEC", map[string]string{"public_listing": "false"})
			return err
		},
		"PATCH without a name": func(svc identity.Service) error {
			_, err := svc.UpdateGroup(context.Background(), privileged(), "g-skysec", "", map[string]string{"public_listing": "false"})
			return err
		},
		"Team settings": func(svc identity.Service) error {
			_, err := svc.SetTeamSettings(context.Background(), privileged(), "g-skysec", identity.TeamSettingsChange{CompetitionManagers: &members})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mem, _, _ := namesTree(t)
			dir := &renamedBeforeWrite{Memory: mem, before: func() {
				mem.PutGroup(identity.Group{ID: "g-skysec", Name: "SKYSEC2", Path: "/UYELER/ARGE/SKYSEC2"})
			}}
			svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{TeamCodes: teamcode.NewMemoryLedger()})
			if err := write(svc); err != nil {
				t.Fatal(err)
			}
			after, _ := mem.GetGroup(context.Background(), "g-skysec")
			if after.Name != "SKYSEC2" || after.Path != "/UYELER/ARGE/SKYSEC2" {
				t.Fatalf("the rename was turned back: %+v", after)
			}
		})
	}
}

// renamedMeanwhile is a Ledger whose lock, when first taken, lets another
// rename land first: the one that held the lock while this one waited.
type renamedMeanwhile struct {
	*teamcode.MemoryLedger
	once   sync.Once
	before func()
}

func (l *renamedMeanwhile) Locked(ctx context.Context, write func(context.Context, teamcode.Records) error) error {
	l.once.Do(l.before)
	return l.MemoryLedger.Locked(ctx, write)
}

// Two renames of one Group at once (A to B, A to C): the second reads the
// Group again inside the lock, so it gives up B, not A. B is checked
// against core's records and retired; A, retired by the first, is not
// asked again.
func TestService_RenameReadsTheGroupInsideTheLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		held    bool
		want    string
		retired string
	}{
		{name: "the name given meanwhile is named by a record", held: true, want: identity.CodeCodeInUse},
		{name: "the name given meanwhile is retired", retired: "SKYSEC2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, _, _ := namesTree(t)
			ledger := &renamedMeanwhile{MemoryLedger: teamcode.NewMemoryLedger()}
			ledger.before = func() {
				dir.PutGroup(identity.Group{ID: "g-skysec", Name: "SKYSEC2", Path: "/UYELER/ARGE/SKYSEC2"})
				if tc.held {
					ledger.Hold("SKYSEC2")
				}
			}
			svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{TeamCodes: ledger})
			_, err := svc.UpdateGroup(context.Background(), privileged(), "g-skysec", "SKYSEC3", nil)
			after, _ := dir.GetGroup(context.Background(), "g-skysec")
			var structure *identity.TeamStructureError
			if tc.want != "" {
				if !errors.As(err, &structure) || structure.Code != tc.want {
					t.Fatalf("rename: %v; want %s", err, tc.want)
				}
				if after.Name != "SKYSEC2" || len(ledger.Retired()) != 0 {
					t.Fatalf("a refused rename changed something: %+v, retired %v", after, ledger.Retired())
				}
				return
			}
			if err != nil || after.Name != "SKYSEC3" {
				t.Fatalf("rename: %+v, %v", after, err)
			}
			if retired := ledger.Retired(); len(retired) != 1 || retired[tc.retired] != teamcode.ReasonRenamed {
				t.Fatalf("retired %v, want %s", retired, tc.retired)
			}
		})
	}
}

// A member creates and renames nothing: the rule comes after the decision.
func TestService_GroupNamesAfterTheDecision(t *testing.T) {
	t.Parallel()
	_, _, svc := namesTree(t)
	ctx := context.Background()
	if _, err := svc.CreateGroup(ctx, member(), "g-arge", "admin"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("member create: %v", err)
	}
	if _, err := svc.UpdateGroup(ctx, member(), "g-weblab", "ADMIN", nil); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("member rename: %v", err)
	}
	// A member of a Group named ADMIN under a team is no Privileged caller.
	fake := authz.Principal{ID: "fake", Groups: []string{"/UYELER/ARGE/WEBLAB/ADMIN"}}
	if _, err := svc.CreateGroup(ctx, fake, "g-arge", "NEWLAB"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("fake ADMIN create: %v", err)
	}
}

// With team delegation on a Leader group is
// made only by naming a Leader: the Privileged routes no longer open one by
// hand, rename a Group to one (a Sub-team to its Team's LIDERLER, above,
// is refused), or put a Group under one. Off, they do as before.
func TestService_LeaderGroupsOnlyByNamingALeader(t *testing.T) {
	t.Parallel()
	dir, _, _ := namesTree(t)
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(policy), identity.Options{
		TeamCodes:  teamcode.NewMemoryLedger(),
		Delegation: identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{}),
	})
	ctx := context.Background()
	if _, err := svc.CreateGroup(ctx, privileged(), "g-skysec", "LIDERLER"); refusal(err) != teamcode.ReservedName {
		t.Errorf("LIDERLER by hand: %v", err)
	}
	if _, err := svc.CreateGroup(ctx, privileged(), "g-agc", "KOORDINATORLER"); refusal(err) != teamcode.ReservedName {
		t.Errorf("KOORDINATORLER by hand: %v", err)
	}
	if _, err := svc.UpdateGroup(ctx, privileged(), "g-agc", "LIDERLER", nil); refusal(err) != teamcode.ReservedName {
		t.Errorf("a Sub-team to its team's LIDERLER: %v", err)
	}
	if _, err := svc.CreateGroup(ctx, privileged(), "g-weblab-l", "UNDERLAB"); !errors.Is(err, identity.ErrInvalid) {
		t.Errorf("a Group under a Leader group: %v", err)
	}
	if _, err := svc.CreateGroup(ctx, privileged(), "g-skysec", "SKYSEC-ALT"); err != nil {
		t.Errorf("a Sub-team: %v", err)
	}
	for _, g := range []string{"/UYELER/ARGE/SKYSEC/LIDERLER", "/UYELER/ARGE/ALGOLAB/AGC/KOORDINATORLER", "/UYELER/ARGE/WEBLAB/LIDERLER/UNDERLAB"} {
		if _, err := dir.GetGroup(ctx, g); !errors.Is(err, identity.ErrNotFound) {
			t.Errorf("%s was made: %v", g, err)
		}
	}
}
