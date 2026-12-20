package problemreport

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

func TestProblemReportPatchInput(t *testing.T) {
	const at = `"updatedAt":"2026-12-01T12:34:56.123456Z"`
	for _, bad := range []string{
		`null`, `[]`, `{"answer":"x"}`, `{"updatedAt":1,"status":"closed"}`,
		`{` + at + `}`, `{` + at + `,"unknown":1}`, `{` + at + `,"answer":null,"status":"closed"}`,
		`{` + at + `,"answer":"x","\u0061nswer":"y"}`, `{` + at + `,"Answer":"x"}`, `{` + at + `,"answer":1}`,
		`{` + at + `,"status":true}`, `{` + at + `,"status":"invalid"}`, `{` + at + `,"answer":" \n "}`,
		`{` + at + `,"status":null,"answer":"x"}`, `{` + at + `,"status":"open","answer":""}`,
		`{` + at + `,"answer":"\u0000"}`, `{` + at + `,"answer":"` + string([]byte{0xff}) + `"}`,
	} {
		var p Patch
		err := json.Unmarshal([]byte(bad), &p)
		if err == nil {
			err = p.validate()
		}
		var invalid *InvalidError
		if !errors.As(err, &invalid) || len(invalid.Fields) == 0 {
			t.Fatalf("invalid input %q: %v", bad, err)
		}
	}
	var p Patch
	if err := json.Unmarshal([]byte(`{`+at+`,"answer":"İlk satır\nİkinci satır","status":"closed"}`), &p); err != nil || p.validate() != nil ||
		p.Answer == nil || *p.Answer != "İlk satır\nİkinci satır" || p.Status == nil || *p.Status != "closed" || p.UpdatedAt.Nanosecond() != 123456000 {
		t.Fatal("valid partial update")
	}
}

// updateMemory models the store's transaction. The decision that runs under
// its lock is shared with the database implementation.
type updateMemory struct {
	teamReadStore
	mu         sync.Mutex
	current    Report
	by         uuid.UUID
	notices    []uuid.UUID
	failNotice bool
	writes     int
}

func (m *updateMemory) teamUpdate(_ context.Context, u teamUpdate) (TeamDetail, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u.ref != m.ref || u.id != m.current.ID {
		return TeamDetail{}, ErrNotFound
	}
	change, err := u.changes(m.current)
	if err != nil {
		return TeamDetail{}, err
	}
	if a := change.answer; a != nil {
		if m.failNotice {
			return TeamDetail{}, ErrUnavailable
		}
		m.current.Answer, m.by = &a.text, a.by
		m.notices = append(m.notices, a.noticeID)
	}
	if change.status != "" {
		m.current.Status = change.status
	}
	if change.status != "" || change.answer != nil {
		m.current.UpdatedAt = m.current.UpdatedAt.Add(time.Microsecond)
		m.writes++
	}
	return TeamDetail{Report: m.current, Reporter: &Reporter{ID: m.ref.reporter, DisplayName: "Ada A"}}, nil
}

func newUpdateFixture() (*TeamService, *updateMemory, *reportDirectory) {
	ref := reportRef{app: "skyapp", team: uuid.New(), reporter: uuid.New()}
	store := &updateMemory{teamReadStore: teamReadStore{ref: ref}, current: Report{
		ID: uuid.New(), App: ref.app, Status: "open", UpdatedAt: time.UnixMicro(1700000000123456).UTC(),
	}}
	dir := &reportDirectory{current: authz.Principal{ID: uuid.NewString()}, member: true}
	az := NewAuthorizer(owners{ref.app: ref.team}, dir, dir, authz.DefaultPolicy())
	return NewTeamService(store, az), store, dir
}

func TestProblemReportPatchChanges(t *testing.T) {
	ctx := t.Context()
	s, m, dir := newUpdateFixture()
	patch := func(p Patch) (TeamDetail, error) { return s.Patch(ctx, dir.current, m.current.ID, p) }
	closed, first, next := "closed", "İlk yanıt", "Düzeltme\nİkinci satır"
	open := "open"
	// Setting the existing status is not a change, even when the same
	// instant is supplied with a different RFC3339 offset.
	if _, err := patch(Patch{UpdatedAt: m.current.UpdatedAt.In(time.FixedZone("local", 3*3600)), Status: &open}); err != nil || m.writes != 0 {
		t.Fatal("unchanged open status")
	}
	in := Patch{UpdatedAt: m.current.UpdatedAt, Answer: &first}
	d, err := patch(in)
	by := m.by
	if err != nil || d.Status != "open" || d.Answer == nil || *d.Answer != first || by.String() != dir.current.ID || d.Reporter == nil ||
		!d.UpdatedAt.After(in.UpdatedAt) || len(m.notices) != 1 || m.notices[0] == uuid.Nil {
		t.Fatalf("answer: %+v %v", d, err)
	}
	if _, err := patch(in); err != ErrChanged {
		t.Fatal("stale retry")
	}
	dir.current.ID = uuid.NewString()
	in.UpdatedAt = d.UpdatedAt
	if same, err := patch(in); err != nil || !same.UpdatedAt.Equal(d.UpdatedAt) || m.by != by || len(m.notices) != 1 || m.writes != 1 {
		t.Fatal("unchanged answer")
	}
	in.Answer = &next
	m.failNotice = true
	if _, err := patch(in); err != ErrUnavailable || *m.current.Answer != first || m.writes != 1 {
		t.Fatal("failed notification still changed report")
	}
	m.failNotice = false
	d, err = patch(in)
	if err != nil || d.Answer == nil || *d.Answer != next || d.Status != "open" || m.by.String() != dir.current.ID || len(m.notices) != 2 || m.notices[0] == m.notices[1] {
		t.Fatal("correction")
	}
	dir.current.ID = uuid.NewString()
	by = m.by
	d, err = patch(Patch{UpdatedAt: d.UpdatedAt, Status: &closed})
	if err != nil || d.Status != "closed" || d.Answer == nil || *d.Answer != next || m.by != by || len(m.notices) != 2 || m.writes != 3 {
		t.Fatal("status-only update")
	}
	if _, err := patch(Patch{UpdatedAt: d.UpdatedAt, Answer: &first}); err == nil || m.writes != 3 {
		t.Fatal("closed report changed")
	}
	if _, err := patch(Patch{UpdatedAt: d.UpdatedAt, Status: &closed, Answer: &first}); err == nil || m.writes != 3 {
		t.Fatal("reply changed without reopening")
	}
	reopened, err := patch(Patch{UpdatedAt: d.UpdatedAt, Status: &open})
	if err != nil || reopened.Status != "open" || reopened.Answer == nil || *reopened.Answer != next || m.by != by || m.writes != 4 || len(m.notices) != 2 {
		t.Fatal("reopen lost the answer or notified the reporter")
	}
	if _, err := patch(Patch{UpdatedAt: d.UpdatedAt, Answer: &first}); err != ErrChanged {
		t.Fatal("old version after reopening")
	}
	fixed, err := patch(Patch{UpdatedAt: reopened.UpdatedAt, Answer: &first})
	if err != nil || fixed.Answer == nil || *fixed.Answer != first || m.writes != 5 || len(m.notices) != 3 || m.notices[0] == m.notices[2] {
		t.Fatal("new answer after reopening")
	}
}

func TestProblemReportPatchAnswerWhitespace(t *testing.T) {
	ctx := t.Context()
	s, m, dir := newUpdateFixture()
	by := uuid.New()
	old, padded := "Çözüldü", " Çözüldü\n"
	m.current.Answer, m.by = &old, by
	p := Patch{UpdatedAt: m.current.UpdatedAt, Answer: &padded}
	send := func() (TeamDetail, error) { return s.Patch(ctx, dir.current, m.current.ID, p) }
	if d, err := send(); err != nil || !d.UpdatedAt.Equal(p.UpdatedAt) || m.writes != 0 || len(m.notices) != 0 || m.by != by {
		t.Fatal("outer whitespace alone created a revision")
	}

	// Older rows may already have surrounding spaces. A reopen must
	// preserve even the stored spelling of an otherwise unchanged answer.
	open := "open"
	m.current.Status, m.current.Answer = "closed", &padded
	p.Status, p.Answer = &open, &old
	d, err := send()
	if err != nil || d.Status != open || d.Answer == nil || *d.Answer != padded || m.writes != 1 || len(m.notices) != 0 || m.by != by {
		t.Fatal("reopening rewrote the answer")
	}
	if _, err := send(); err != ErrChanged || m.writes != 1 || len(m.notices) != 0 {
		t.Fatal("equivalent answer bypassed the version check")
	}
	body := "\n\tİlk satır\n\n  İkinci satır.\r\n"
	p = Patch{UpdatedAt: d.UpdatedAt, Answer: &body}
	d, err = send()
	if err != nil || d.Answer == nil || *d.Answer != "İlk satır\n\n  İkinci satır." || m.by.String() != dir.current.ID || m.writes != 2 || len(m.notices) != 1 {
		t.Fatal("new answer must keep interior formatting and notify once")
	}
}

func TestProblemReportPatchReopen(t *testing.T) {
	for _, same := range []bool{true, false} {
		s, m, dir := newUpdateFixture()
		old, answer, open := "İlk yanıt", "Düzeltilmiş yanıt", "open"
		by := uuid.New()
		m.current.Status, m.current.Answer, m.by = "closed", &old, by
		want := 1
		if same {
			answer, want = old, 0
		}
		p := Patch{UpdatedAt: m.current.UpdatedAt, Status: &open, Answer: &answer}
		if !same {
			m.failNotice = true
			if _, err := s.Patch(t.Context(), dir.current, m.current.ID, p); err != ErrUnavailable || m.current.Status != "closed" || m.writes != 0 {
				t.Fatal("failed notice still reopened the report")
			}
			m.failNotice = false
		}
		for range 2 {
			d, err := s.Patch(t.Context(), dir.current, m.current.ID, p)
			if err != nil || d.Status != "open" || d.Answer == nil || *d.Answer != answer || m.writes != 1 || len(m.notices) != want || (m.by == by) != same {
				t.Fatalf("reopen with same answer=%v: %v", same, err)
			}
			p.UpdatedAt = d.UpdatedAt
		}
	}
}

func TestProblemReportPatchScope(t *testing.T) {
	ctx := t.Context()
	_, m, people := newUpdateFixture()
	dir := identity.NewMemory()
	actor := uuid.MustParse(people.current.ID)
	dir.PutUser(identity.Person{ID: actor})
	group := identity.Group{ID: m.ref.team.String(), Name: "MOBILAB", Path: "/UYELER/ARGE/MOBILAB"}
	dir.PutGroup(identity.Group{ID: uuid.NewString(), Name: "UYELER", Path: "/UYELER"})
	dir.PutGroup(identity.Group{ID: uuid.NewString(), Name: "ARGE", Path: "/UYELER/ARGE"})
	dir.PutGroup(group)
	if err := dir.AddMember(ctx, group.ID, actor); err != nil {
		t.Fatal(err)
	}
	policy := authz.DefaultPolicy()
	teams := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	s := NewTeamService(m, NewAuthorizer(owners{m.ref.app: m.ref.team}, people, teams, policy))
	token := authz.Principal{ID: actor.String(), Groups: []string{"/ADMIN"}}
	m.current.Status = "closed"
	open, answer := "open", "Ek açıklama"
	in := Patch{UpdatedAt: m.current.UpdatedAt, Status: &open, Answer: &answer}
	try := func(want error) {
		t.Helper()
		if _, err := s.Patch(ctx, token, m.current.ID, in); err != want {
			t.Fatalf("scope: got %v, want %v", err, want)
		}
	}
	try(ErrForbidden) // members have no grant by default
	group.Attributes = map[string]string{identity.TeamAttrProblemReportAccess: "members"}
	dir.PutGroup(group)
	people.current.Groups = []string{"/DK"}
	try(ErrForbidden)
	people.current.Groups = nil
	try(nil)
	in.UpdatedAt = m.current.UpdatedAt
	answer = "Bir düzeltme"
	for _, setting := range []string{"leaders", "members "} {
		group.Attributes = map[string]string{identity.TeamAttrProblemReportAccess: setting}
		dir.PutGroup(group)
		try(ErrForbidden)
	}
	if m.writes != 1 || len(m.notices) != 1 {
		t.Fatal("narrowed access still allowed a write")
	}
}

func TestProblemReportPatchClose(t *testing.T) {
	s, m, dir := newUpdateFixture()
	closed := "closed"
	in := Patch{UpdatedAt: m.current.UpdatedAt, Status: &closed}
	for range 2 {
		d, err := s.Patch(t.Context(), dir.current, m.current.ID, in)
		if err != nil || d.Status != "closed" || d.Answer != nil || m.by != uuid.Nil || len(m.notices) != 0 || m.writes != 1 {
			t.Fatal("close without answering")
		}
		in.UpdatedAt = d.UpdatedAt
	}
}

func TestProblemReportPatchAccess(t *testing.T) {
	ctx := t.Context()
	s, m, dir := newUpdateFixture()
	p := authz.Principal{ID: dir.current.ID, Groups: []string{"/ADMIN"}}
	answer := "Güncel yanıt"
	in := Patch{UpdatedAt: m.current.UpdatedAt, Answer: &answer}
	do := func() (TeamDetail, error) { return s.Patch(ctx, p, m.current.ID, in) }
	deny := func() {
		t.Helper()
		if d, err := do(); err != ErrForbidden || d.ID != uuid.Nil || m.writes != 0 {
			t.Fatalf("unauthorized update: %v", err)
		}
	}
	dir.current.Groups = []string{"/DK"}
	deny()
	dir.current.Groups = nil
	dir.member = false
	deny()
	m.ref.reporter = uuid.MustParse(p.ID)
	deny()
	// The app's new Team does not inherit an earlier owner's report.
	dir.member = true
	m.ref.team = uuid.New()
	deny()
	// YK still manages it.
	dir.current.Groups = []string{"/YK"}
	readOnly := NewTeamService(&m.teamReadStore, s.auth)
	if _, err := readOnly.Patch(ctx, p, m.current.ID, in); err != ErrUnavailable {
		t.Fatal("missing update store")
	}
	if d, err := do(); err != nil || d.Reporter != nil || m.writes != 1 {
		t.Fatal("own view exposed reporter")
	}
}

func TestProblemReportPatchConcurrent(t *testing.T) {
	ctx := t.Context()
	for _, target := range []string{"closed", "open"} {
		s, m, dir := newUpdateFixture()
		if target == "open" {
			old := "İlk çözüm"
			m.current.Status, m.current.Answer = "closed", &old
		}
		text := "Güncel çözüm"
		in := Patch{UpdatedAt: m.current.UpdatedAt, Answer: &text, Status: &target}
		id := m.current.ID
		var wg sync.WaitGroup
		var errs [2]error
		for i := range errs {
			wg.Go(func() { _, errs[i] = s.Patch(ctx, dir.current, id, in) })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs[:]...), ErrChanged) || m.writes != 1 ||
			len(m.notices) != 1 || m.current.Status != target || m.current.Answer == nil || *m.current.Answer != text {
			t.Fatalf("competing edits to %s: %v", target, errs)
		}
	}
}
