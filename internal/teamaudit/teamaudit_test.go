package teamaudit

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func validRecord() Record {
	return Record{
		Actor:        Actor{ID: uuid.New(), Basis: BasisPrivileged, Client: "admin-panel", CorrelationID: "req-1"},
		Action:       ActionMemberAdd,
		GroupID:      uuid.NewString(),
		GroupPath:    "/UYELER/ARGE/WEBLAB",
		TargetUserID: uuid.New(),
	}
}

// A row the table would refuse is refused before it is written, with a
// code: the write then stops (503), it does not go on unrecorded.
func TestRecordNormalizeRefusesWhatTheTableRefuses(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*Record)
		code   string
	}{
		"no actor":                       {func(r *Record) { r.Actor.ID = uuid.Nil }, "no_actor"},
		"no basis":                       {func(r *Record) { r.Actor.Basis = "" }, "invalid_basis"},
		"privileged through a team":      {func(r *Record) { r.Actor.ViaGroupID = uuid.NewString() }, "invalid_basis"},
		"leader without a team":          {func(r *Record) { r.Actor.Basis = BasisLeader }, "invalid_basis"},
		"no basis through a team":        {func(r *Record) { r.Actor.Basis, r.Actor.ViaGroupID = BasisNone, uuid.NewString() }, "invalid_basis"},
		"unknown action":                 {func(r *Record) { r.Action = "member.promote" }, "invalid_action"},
		"no group":                       {func(r *Record) { r.GroupID = "" }, "no_group"},
		"group id not a uuid":            {func(r *Record) { r.GroupID = "g-uyeler" }, "invalid_group"},
		"relative path":                  {func(r *Record) { r.GroupPath = "UYELER" }, "invalid_path"},
		"path too long":                  {func(r *Record) { r.GroupPath = "/" + strings.Repeat("a", MaxPath) }, "invalid_path"},
		"member action without a person": {func(r *Record) { r.TargetUserID = uuid.Nil }, "invalid_target"},
		"group action with a person":     {func(r *Record) { r.Action = ActionGroupRoles }, "invalid_target"},
	} {
		r := validRecord()
		c.change(&r)
		if _, got := r.normalize(); got != c.code {
			t.Errorf("%s: %q, want %q", name, got, c.code)
		}
	}
	r := validRecord()
	r.Actor.Basis, r.Actor.ViaGroupID = BasisLeader, uuid.NewString()
	if _, bad := r.normalize(); bad != "" {
		t.Fatalf("leader: %s", bad)
	}
	create := validRecord()
	create.Action, create.GroupID, create.TargetUserID = ActionTeamCreate, "", uuid.Nil
	if _, bad := create.normalize(); bad != "" {
		t.Fatalf("create without its id: %s", bad)
	}
}

// Texts are cut to their limits, a caller's request id that is not a plain
// token is not kept, and only the recorded attributes keep their values.
func TestRecordNormalizeCutsAndKeepsOnlyWhatARowHolds(t *testing.T) {
	t.Parallel()
	r := validRecord()
	r.Actor.CorrelationID = "ada@example.com <script>"
	r.Actor.Client = strings.Repeat("c", 300)
	r.After = &State{
		Code: strings.Repeat("K", 300),
		Attributes: map[string]string{
			"description_tr": strings.Repeat("ç", 400),
			"contact_email":  "ada@example.com",
		},
		OtherAttributes: []string{"b", "a", "b", strings.Repeat("x", 100)},
		Roles:           []string{"core:events:manage", "core:events:manage", "cms:access"},
	}
	got, bad := r.normalize()
	if bad != "" {
		t.Fatal(bad)
	}
	if got.Actor.CorrelationID != "" || len([]rune(got.Actor.Client)) != MaxIdentifier {
		t.Fatalf("actor %+v", got.Actor)
	}
	if len([]rune(got.After.Code)) != MaxIdentifier || len([]rune(got.After.Attributes["description_tr"])) != MaxText {
		t.Fatalf("not cut: %d %d", len(got.After.Code), len(got.After.Attributes["description_tr"]))
	}
	if _, kept := got.After.Attributes["contact_email"]; kept {
		t.Fatal("an attribute outside the recorded ones kept its value")
	}
	if !reflect.DeepEqual(got.After.OtherAttributes, []string{"a", "b", strings.Repeat("x", MaxAttributeName)}) {
		t.Fatalf("others %v", got.After.OtherAttributes)
	}
	if !reflect.DeepEqual(got.After.Roles, []string{"cms:access", "core:events:manage"}) {
		t.Fatalf("roles %v", got.After.Roles)
	}
	if r.After.Code == got.After.Code {
		t.Fatal("normalize changed the caller's state")
	}
}

func TestAttributeChangeKeepsValuesOfRecordedAttributesOnly(t *testing.T) {
	t.Parallel()
	before, after, others := AttributeChange(
		map[string]string{"display_name_tr": "Web", "public_listing": "true", "secret_note": "x", "same": "1"},
		map[string]string{"display_name_tr": "Web Lab", "team_door_scan": "true", "secret_note": "y", "same": "1"},
	)
	if !reflect.DeepEqual(before, map[string]string{"display_name_tr": "Web", "public_listing": "true"}) ||
		!reflect.DeepEqual(after, map[string]string{"display_name_tr": "Web Lab", "team_door_scan": "true"}) ||
		!reflect.DeepEqual(others, []string{"secret_note"}) {
		t.Fatalf("before %v after %v others %v", before, after, others)
	}
	before, after, others = AttributeChange(map[string]string{"a": "1"}, map[string]string{"a": "1"})
	if before != nil || after != nil || others != nil {
		t.Fatal("no change recorded a change")
	}
}

func TestMemoryWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := NewMemory()
	id, err := m.Begin(ctx, validRecord())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Finish(ctx, id, OutcomeOK, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish(ctx, id, OutcomeFailed, "not_found", nil); !errors.Is(err, ErrNotPending) {
		t.Fatalf("finished twice: %v", err)
	}
	if err := m.Finish(ctx, id, OutcomeFailed, "", nil); err == nil {
		t.Fatal("failed without a code")
	}
	create := validRecord()
	create.Action, create.GroupID, create.TargetUserID = ActionTeamCreate, "", uuid.Nil
	createID, err := m.Begin(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	newID := uuid.NewString()
	if err := m.Finish(ctx, createID, OutcomeOK, "", &State{ID: newID, Path: "/UYELER/ARGE/WEBLAB"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Deny(ctx, validRecord(), "forbidden"); err != nil {
		t.Fatal(err)
	}
	rows := m.Rows()
	if len(rows) != 3 || rows[0].Outcome != OutcomeOK || rows[1].GroupID != newID || rows[2].Outcome != OutcomeDenied || rows[2].ErrorCode != "forbidden" {
		t.Fatalf("rows %+v", rows)
	}
	m.SetUnavailable(true)
	if _, err := m.Begin(ctx, validRecord()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("down: %v", err)
	}
	if err := m.Deny(ctx, validRecord(), "forbidden"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("down deny: %v", err)
	}
}

func TestActorTravelsInTheContext(t *testing.T) {
	t.Parallel()
	if _, ok := ActorFrom(context.Background()); ok {
		t.Fatal("actor from nowhere")
	}
	a := Actor{ID: uuid.New(), Basis: BasisPrivileged}
	got, ok := ActorFrom(WithActor(context.Background(), a))
	if !ok || got != a {
		t.Fatalf("actor %+v", got)
	}
}

// A caller with no basis for the change appears only in a denied row: a
// change that is made always has one.
func TestBasisNoneOnlyDenied(t *testing.T) {
	t.Parallel()
	m := NewMemory()
	r := validRecord()
	r.Actor.Basis = BasisNone
	if _, err := m.Begin(context.Background(), r); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("begun without a basis: %v", err)
	}
	if err := m.Deny(context.Background(), r, "forbidden"); err != nil {
		t.Fatalf("denied without a basis: %v", err)
	}
	if rows := m.Rows(); len(rows) != 1 || rows[0].Outcome != OutcomeDenied || rows[0].Actor.Basis != BasisNone {
		t.Fatalf("rows %+v", rows)
	}
}

// A user.* row is about the person alone: a target, no Group, no path; its
// account fields are kept, sorted and cut like the other names.
func TestUserRowsTargetThePersonAlone(t *testing.T) {
	t.Parallel()
	person := Record{
		Actor:  Actor{ID: uuid.New(), Basis: BasisPrivileged, Client: "admin", CorrelationID: "req-1"},
		Action: ActionUserPasswordSet, TargetUserID: uuid.New(),
		After: &State{Temporary: new(bool), RequiredActions: []string{"VERIFY_EMAIL", "UPDATE_PASSWORD", "VERIFY_EMAIL"}},
	}
	got, bad := person.normalize()
	if bad != "" {
		t.Fatalf("user row: %s", bad)
	}
	if !reflect.DeepEqual(got.After.RequiredActions, []string{"UPDATE_PASSWORD", "VERIFY_EMAIL"}) || got.After.Temporary == nil {
		t.Fatalf("after = %+v", got.After)
	}
	for name, c := range map[string]struct {
		change func(*Record)
		code   string
	}{
		"no person":  {func(r *Record) { r.TargetUserID = uuid.Nil }, "invalid_target"},
		"a group":    {func(r *Record) { r.GroupID = uuid.NewString() }, "invalid_path"},
		"a path":     {func(r *Record) { r.GroupPath = "/UYELER" }, "invalid_path"},
		"no actor":   {func(r *Record) { r.Actor.ID = uuid.Nil }, "no_actor"},
		"bad action": {func(r *Record) { r.Action = "user.impersonate" }, "invalid_action"},
	} {
		r := person
		c.change(&r)
		if _, got := r.normalize(); got != c.code {
			t.Errorf("%s: %q, want %q", name, got, c.code)
		}
	}
	for _, action := range UserActions {
		if !action.IsUser() || !slicesContains(Actions, action) {
			t.Fatalf("%s is not a user action the table accepts", action)
		}
	}
}

// A year of the club memberships has no Group and no person, and its row
// keeps the days and the fee, never a note.
func TestMembershipYearRowsHaveNoTarget(t *testing.T) {
	t.Parallel()
	season := uuid.NewString()
	year := Record{
		Actor:  Actor{ID: uuid.New(), Basis: BasisPrivileged, Client: "admin", CorrelationID: "req-1"},
		Action: ActionMembershipYear,
		After:  &State{MembershipYear: &MembershipYearInfo{SeasonID: season, StartsOn: "2026-10-01", EndsOn: "2027-09-30", FeeKurus: 2000, NoteChanged: true}},
	}
	got, bad := year.normalize()
	if bad != "" {
		t.Fatalf("year row: %s", bad)
	}
	if want := (MembershipYearInfo{SeasonID: season, StartsOn: "2026-10-01", EndsOn: "2027-09-30", FeeKurus: 2000, NoteChanged: true}); *got.After.MembershipYear != want {
		t.Fatalf("after = %+v", got.After.MembershipYear)
	}
	for name, c := range map[string]struct {
		change func(*Record)
		code   string
	}{
		"a person": {func(r *Record) { r.TargetUserID = uuid.New() }, "invalid_target"},
		"a group":  {func(r *Record) { r.GroupID = uuid.NewString() }, "invalid_path"},
		"a path":   {func(r *Record) { r.GroupPath = "/UYELER" }, "invalid_path"},
	} {
		r := year
		c.change(&r)
		if _, got := r.normalize(); got != c.code {
			t.Errorf("%s: %q, want %q", name, got, c.code)
		}
	}
	year.After = &State{MembershipYear: &MembershipYearInfo{SeasonID: "2026"}}
	if got, _ := year.normalize(); got.After.MembershipYear != nil {
		t.Errorf("a year without a Season's id was kept: %+v", got.After.MembershipYear)
	}
	renewal := year
	renewal.Action, renewal.After = ActionMembershipRenewalMail, &State{RenewalMail: &RenewalMailInfo{SeasonID: season, People: 87}}
	if got, bad := renewal.normalize(); bad != "" || *got.After.RenewalMail != (RenewalMailInfo{SeasonID: season, People: 87}) {
		t.Errorf("a renewal mail's row: %q, %+v", bad, got.After)
	}
}

func slicesContains(actions []Action, a Action) bool {
	for _, x := range actions {
		if x == a {
			return true
		}
	}
	return false
}

// A way the table does not know is refused with a code; every known one
// and none pass.
func TestRecordNormalizeVia(t *testing.T) {
	t.Parallel()
	for _, via := range append([]Via{""}, Vias...) {
		r := validRecord()
		r.Via = via
		if via == ViaConsole {
			// The console's way goes with the console's basis only.
			if _, bad := r.normalize(); bad != "invalid_basis" {
				t.Errorf("console with a privileged basis: %q", bad)
			}
			r.Actor.Basis = BasisConsole
		}
		if _, bad := r.normalize(); bad != "" {
			t.Errorf("%q: %s", via, bad)
		}
	}
	r := validRecord()
	r.Via = "import"
	if _, bad := r.normalize(); bad != "invalid_via" {
		t.Fatalf("unknown way: %q", bad)
	}
	if got := r.withVia(WithVia(context.Background(), ViaInvitation)).Via; got != "import" {
		t.Fatalf("the context replaced the record's own way: %q", got)
	}
}

// A co_organizer.* row targets the Event's Owner team, or no Group for an
// Event without one (then no path either), and never a person: the person
// is in its state, an id alone; its choices are kept.
func TestCoOrganizerRows(t *testing.T) {
	t.Parallel()
	person := uuid.NewString()
	row := Record{
		Actor:  Actor{ID: uuid.New(), Basis: BasisPrivileged},
		Action: ActionCoOrganizerAdd, GroupID: uuid.NewString(), GroupPath: "/UYELER/YK",
		After: &State{EventID: uuid.NewString(), Code: "WEBLAB", Management: "members", Visibility: "helper"},
	}
	got, bad := row.normalize()
	if bad != "" || got.After.Code != "WEBLAB" || got.After.Management != "members" || got.After.Visibility != "helper" {
		t.Fatalf("team row %q %+v", bad, got.After)
	}
	noGroup := row
	noGroup.GroupID, noGroup.GroupPath = "", ""
	noGroup.After = &State{EventID: uuid.NewString(), PersonID: person}
	if got, bad := noGroup.normalize(); bad != "" || got.After.PersonID != person {
		t.Fatalf("an Event without an Owner team %q %+v", bad, got.After)
	}
	for name, change := range map[string]func(r *Record){
		"a path without a Group": func(r *Record) { r.GroupID, r.GroupPath = "", "/UYELER/YK" },
		"a target person":        func(r *Record) { r.TargetUserID = uuid.New() },
	} {
		r := row
		change(&r)
		if _, bad := r.normalize(); bad == "" {
			t.Errorf("%s was taken", name)
		}
	}
	if got, _ := (Record{Actor: row.Actor, Action: ActionCoOrganizerRemove, GroupID: row.GroupID, GroupPath: row.GroupPath,
		Before: &State{PersonID: "Ada"}}).normalize(); got.Before.PersonID != "" {
		t.Fatalf("a name kept as the person: %+v", got.Before)
	}
	for _, action := range []Action{ActionCoOrganizerAdd, ActionCoOrganizerRemove, ActionCoOrganizerChange} {
		if !action.IsCoOrganizer() || !slicesContains(Actions, action) {
			t.Errorf("%s", action)
		}
	}
}
