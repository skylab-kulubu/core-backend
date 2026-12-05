package news

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The names core's accounts give: the profile name, "Silinmiş kullanıcı"
// for an account being erased and for the erased subject, none for a
// person core has no row of or whose profile has no name.
func TestAccountNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := user.NewMemoryStore()
	named, erased, nameless, unknown := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, u := range []user.User{
		{ID: named, Email: "a@example.test", FirstName: "Ayşe", LastName: "Yılmaz ", Username: "u-a"},
		{ID: erased, Email: "b@example.test", FirstName: "Bora", LastName: "Kaya", Username: "u-b"},
		{ID: nameless, Email: "c@example.test", Username: "u-c"},
	} {
		if _, _, err := store.Upsert(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.RequestDeletion(ctx, erased, nil); err != nil {
		t.Fatal(err)
	}
	got, err := AccountNames{Accounts: store}.DisplayNames(ctx, []uuid.UUID{named, erased, nameless, unknown, user.DeletedSubject})
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]string{named: "Ayşe Yılmaz", erased: user.DeletedDisplayName, user.DeletedSubject: user.DeletedDisplayName}
	if len(got) != len(want) {
		t.Fatalf("names %v, want %v", got, want)
	}
	for id, name := range want {
		if got[id] != name {
			t.Fatalf("%s: %q, want %q", id, got[id], name)
		}
	}
	if none, err := (AccountNames{Accounts: store}).DisplayNames(ctx, nil); err != nil || len(none) != 0 {
		t.Fatalf("no one: %v, %v", none, err)
	}
}

// fakeNames answers names and counts its reads.
type fakeNames struct {
	names map[uuid.UUID]string
	reads [][]uuid.UUID
	err   error
}

func (f *fakeNames) DisplayNames(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	f.reads = append(f.reads, ids)
	if f.err != nil {
		return nil, f.err
	}
	out := map[uuid.UUID]string{}
	for _, id := range ids {
		if name, ok := f.names[id]; ok {
			out[id] = name
		}
	}
	return out, nil
}

// A News's answer names its author and the people of its draft, the
// version waiting, the live one and the last that came back, read once;
// a person without a name is left out; without Names, no one.
func TestViewPeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	author, editor, member, leader, yk, gone := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	names := &fakeNames{names: map[uuid.UUID]string{author: "Yazar K", editor: "Editör K", member: "Üye K", leader: "Lider K",
		yk: "YK K"}}
	s := &Service{names: names}
	v := View{News: News{CreatedBy: &author,
		Draft:   &Version{CreatedBy: &author, UpdatedBy: &editor},
		Pending: &Version{CreatedBy: &member, Workflow: Workflow{SubmittedBy: &member, LeaderReviewedBy: &leader}},
		Live:    &Version{CreatedBy: &author, Workflow: Workflow{DecidedBy: &yk}}},
		LastDecided: &Version{CreatedBy: &gone, Workflow: Workflow{DecidedBy: &yk}}}
	got, err := s.named(ctx, v)
	if err != nil {
		t.Fatal(err)
	}
	if len(names.reads) != 1 || len(names.reads[0]) != 6 {
		t.Fatalf("reads %v, want one of 6 people", names.reads)
	}
	want := People{author: {"Yazar K"}, editor: {"Editör K"}, member: {"Üye K"}, leader: {"Lider K"}, yk: {"YK K"}}
	if len(got.People) != len(want) {
		t.Fatalf("people %v, want %v", got.People, want)
	}
	for id, p := range want {
		if got.People[id] != p {
			t.Fatalf("%s: %v, want %v", id, got.People[id], p)
		}
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"`+leader.String()+`":{"displayName":"Lider K"}`) {
		t.Fatalf("answer %s", raw)
	}

	none, err := (&Service{}).named(ctx, v)
	if err != nil || none.People == nil || len(none.People) != 0 {
		t.Fatalf("without Names: %v, %v", none.People, err)
	}
	empty, err := s.people(ctx, []*uuid.UUID{nil, nil})
	if err != nil || empty == nil || len(empty) != 0 || len(names.reads) != 1 {
		t.Fatalf("no one: %v, %v, reads %d", empty, err, len(names.reads))
	}
	if raw, _ := json.Marshal(Page{Items: []Summary{}, People: People{}}); !strings.Contains(string(raw), `"people":{}`) {
		t.Fatalf("an empty page: %s", raw)
	}
	failing := &Service{names: &fakeNames{err: context.DeadlineExceeded}}
	if _, err := failing.named(ctx, v); err == nil {
		t.Fatal("a failed read answered")
	}
}

// A list's item carries where the News stands with its readers, since
// when its publication fails, and the version waiting: what it asks for
// itself, who submitted it and who reviewed it.
func TestSummaryPending(t *testing.T) {
	t.Parallel()
	member, leader := uuid.New(), uuid.New()
	submitted, reviewed, failing := time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour), time.Now().Add(-10*time.Minute)
	live := uuid.New()
	pending := &Version{ID: uuid.New(), Number: 3, State: StateInReview,
		Content: Content{Title: "Yeni sürüm", Surfaces: []string{"site:main"}, ChangeNote: "Tarih düzeltildi",
			Email: &Email{Requested: true}},
		Workflow: Workflow{SubmittedBy: &member, SubmittedAt: &submitted, LeaderReviewedBy: &leader, LeaderReviewedAt: &reviewed,
			ApprovedSurfaces: []string{"skyapp"}}}
	n := News{ID: uuid.New(), Kind: KindHaber, CreatedBy: &member, LiveVersionID: &live, Pending: pending,
		Live:      &Version{ID: live, Number: 2, State: StateLive, Content: Content{Title: "Eski"}},
		Inscribed: InscribedState{State: InscribedLive, FailingSince: &failing}}
	got := summaryOf(View{News: n, State: stateOf(n), PendingState: pendingStateOf(n), Publication: publicationOf(n)})
	if got.Publication != PublicationLive || got.FailingSince == nil || !got.FailingSince.Equal(failing) {
		t.Fatalf("publication %q, failing since %v", got.Publication, got.FailingSince)
	}
	p := got.Pending
	if p == nil || p.ID != pending.ID || p.Number != 3 || p.State != StateInReview || p.Title != "Yeni sürüm" ||
		len(p.Surfaces) != 1 || p.Surfaces[0] != "site:main" || !p.EmailRequested || p.ChangeNote != "Tarih düzeltildi" ||
		*p.SubmittedBy != member || !p.SubmittedAt.Equal(submitted) || *p.LeaderReviewedBy != leader ||
		!p.LeaderReviewedAt.Equal(reviewed) {
		t.Fatalf("pending %+v", p)
	}
	if people := pagePeople([]Summary{got}); len(people) != 3 || *people[0] != member || *people[1] != member ||
		*people[2] != leader {
		t.Fatalf("page people %v", people)
	}

	// Nothing waiting: no pending; a version asking for no surface and no
	// e-mail: [] and false.
	alone := summaryOf(View{News: News{Live: n.Live, LiveVersionID: &live}, Publication: PublicationLive})
	if alone.Pending != nil || alone.FailingSince != nil {
		t.Fatalf("nothing waits: %+v", alone)
	}
	raw, err := json.Marshal(alone)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"pending"`) || strings.Contains(string(raw), `"failingSince"`) {
		t.Fatalf("answer %s", raw)
	}
	bare := pendingSummaryOf(&Version{State: StateLeaderReview})
	if bare.Surfaces == nil || len(bare.Surfaces) != 0 || bare.EmailRequested {
		t.Fatalf("bare %+v", bare)
	}
}
