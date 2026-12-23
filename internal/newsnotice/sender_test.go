package newsnotice

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
)

var (
	leader, member, yk, dk, closed, robot = uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	team, sub                             = uuid.New(), uuid.New()
	errDown                               = errors.New("down")
)

// club is Keycloak and core as the sender reads them.
type club struct {
	members map[string][]uuid.UUID
	down    bool
	records []*news.NoticeNews
}

func (c *club) GetGroup(_ context.Context, ref string) (identity.Group, error) {
	if c.down {
		return identity.Group{}, errDown
	}
	paths := map[string]string{team.String(): "/UYELER/ARGE/AIRLAB", sub.String(): "/UYELER/ARGE/AIRLAB/UCUS"}
	if p, ok := paths[ref]; ok {
		ref = p
	}
	if _, ok := c.members[ref]; !ok {
		return identity.Group{}, identity.ErrNotFound
	}
	return identity.Group{ID: ref, Path: ref}, nil
}

func (c *club) Subgroups(context.Context, string) ([]identity.Group, error) { return nil, nil }

func (c *club) Members(_ context.Context, ref string) ([]identity.Person, error) {
	var out []identity.Person
	for _, id := range c.members[ref] {
		out = append(out, identity.Person{ID: id, Enabled: true})
	}
	return out, nil
}

func (c *club) ClientRoleHolders(_ context.Context, client, role string) ([]identity.Group, []identity.Person, error) {
	if c.down || client != "core" || role != authz.RoleNewsApprove {
		return nil, nil, errDown
	}
	return []identity.Group{{ID: "/UYELER/YK", Path: "/UYELER/YK"}}, []identity.Person{{ID: robot}}, nil
}

func (c *club) Recipient(_ context.Context, id uuid.UUID) (teammail.Recipient, teammail.SkipReason, error) {
	if id == closed {
		return teammail.Recipient{}, teammail.SkipInactive, nil
	}
	return teammail.Recipient{Email: "a@example.com", ServiceAccount: id == robot}, "", nil
}

func (c *club) PrincipalFor(_ context.Context, id uuid.UUID) (authz.Principal, error) {
	p := authz.Principal{ID: id.String()}
	for path, ids := range c.members {
		if slices.Contains(ids, id) {
			p.Groups = append(p.Groups, path)
		}
	}
	return p, nil
}

func (c *club) NoticeNews(context.Context, []news.NoticeItem) ([]*news.NoticeNews, error) {
	return c.records, nil
}

type call struct {
	typ, key string
	person   uuid.UUID
	vars     map[string]any
}

type mailer struct {
	calls  []call
	answer map[uuid.UUID]error
}

func (m *mailer) NewsNotice(_ context.Context, typ, key string, person uuid.UUID, vars map[string]any) error {
	m.calls = append(m.calls, call{typ, key, person, vars})
	return m.answer[person]
}

func (m *mailer) people() []uuid.UUID {
	var out []uuid.UUID
	for _, c := range m.calls {
		out = append(out, c.person)
	}
	return out
}

func newSender(t *testing.T, records ...*news.NoticeNews) (*Sender, *club, *mailer) {
	c := &club{records: records, members: map[string][]uuid.UUID{
		"/UYELER/ARGE/AIRLAB": {member}, "/UYELER/ARGE/AIRLAB/LIDERLER": {leader, closed}, "/UYELER/ARGE/AIRLAB/UCUS": {member},
		"/UYELER/ARGE/AIRLAB/UCUS/LIDERLER": {closed}, "/UYELER/YK": {yk}, "/UYELER/DK": {dk},
	}}
	m := &mailer{answer: map[uuid.UUID]error{}}
	policy := authz.DefaultPolicy()
	return &Sender{Records: c, Mailer: m, Directory: c, People: c, Principals: c, Authz: authz.NewAuthorizer(policy),
		LeaderSubgroups: policy.LeaderSubgroups, PrivilegedRoots: []string{"/UYELER/YK", "/UYELER/DK"}, PanelURL: "https://panel.test/", Logf: t.Logf}, c, m
}

func batch(kind, audience string, teamID *uuid.UUID, items int) news.NoticeBatch {
	b := news.NoticeBatch{Template: news.NoticeTemplates[kind], Kind: kind, Audience: audience, TeamID: teamID}
	for range items {
		b.Items = append(b.Items, news.NoticeItem{NewsID: uuid.New()})
	}
	return b
}

func waiting(state string) *news.NoticeNews {
	return &news.NoticeNews{Title: "Atölye", Kind: "haber", OwnerID: &team, Waiting: state, SubmittedBy: &member}
}

// Who each audience is when the notice goes: a Team's Leaders, those above
// when its own cannot be written to, and the approvers by their own rights:
// DK reads only, a closed account and a service account get nothing.
func TestAudiences(t *testing.T) {
	t.Parallel()
	gone := uuid.New()
	for name, tc := range map[string]struct {
		batch news.NoticeBatch
		state string
		want  uuid.UUID
	}{
		"the Leaders":                   {batch(news.NoticeReviewRequested, news.AudienceLeaders, &team, 1), news.StateLeaderReview, leader},
		"those above without any":       {batch(news.NoticeReviewRequested, news.AudienceLeaders, &sub, 1), news.StateLeaderReview, leader},
		"approvers when the Team ended": {batch(news.NoticeReviewRequested, news.AudienceLeaders, &gone, 1), news.StateLeaderReview, yk},
		"the approvers":                 {batch(news.NoticeApprovalRequested, news.AudienceApprovers, nil, 1), news.StateInReview, yk},
	} {
		s, _, m := newSender(t, waiting(tc.state))
		if err := s.NewsNotice(t.Context(), "k", tc.batch); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := m.people(); !slices.Equal(got, []uuid.UUID{tc.want}) {
			t.Errorf("%s: told %v, want %v", name, got, tc.want)
		}
	}
	for _, person := range []uuid.UUID{closed, robot} {
		s, _, m := newSender(t, waiting(""))
		b := batch(news.NoticeDecided, news.AudiencePerson, nil, 1)
		b.PersonID = &person
		if err := s.NewsNotice(t.Context(), "k", b); !errors.Is(err, news.ErrNothingToTell) || len(m.calls) != 0 {
			t.Errorf("a person who cannot be told: %v %v", err, m.calls)
		}
	}
}

// Every type says the same set of variables, so one contract holds for all
// ten templates.
func TestEveryTypeAndItsVariables(t *testing.T) {
	t.Parallel()
	names := []string{"Audience", "Count", "Decision", "Items", "Late", "Live", "NewsKind", "TeamName", "Title", "Url"}
	if len(news.NoticeTemplates) != 10 {
		t.Fatalf("%d types", len(news.NoticeTemplates))
	}
	for kind, typ := range news.NoticeTemplates {
		n := waiting(news.StateInReview)
		n.Live = true
		s, _, m := newSender(t, n)
		b := batch(kind, news.AudienceApprovers, nil, 1)
		b.Items[0].Late, b.Items[0].Decision = true, "approved"
		decision, live := "approved", ""
		switch kind {
		case news.NoticeReminder:
			decision = news.StateInReview
		case news.NoticeDecided:
			live = "yes"
		}
		if err := s.NewsNotice(t.Context(), "k", b); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		c := m.calls[0]
		if c.typ != typ || c.key != "k:"+yk.String()+":v1" {
			t.Errorf("%s: %s %s", kind, c.typ, c.key)
		}
		var got []string
		for name := range c.vars {
			got = append(got, name)
		}
		if slices.Sort(got); !slices.Equal(got, names) {
			t.Errorf("%s: variables %v", kind, got)
		}
		if c.vars["Title"] != "Atölye" || c.vars["Late"] != "yes" || c.vars["Decision"] != decision || c.vars["Live"] != live || c.vars["TeamName"] != "AIRLAB" ||
			c.vars["Url"] != "https://panel.test/news/"+b.Items[0].NewsID.String() {
			t.Errorf("%s: %v", kind, c.vars)
		}
	}
}

// A version decided or withdrawn since, or gone, is not asked about, nor is
// anybody about what they submitted themselves.
func TestOnlyWhatStillWaits(t *testing.T) {
	t.Parallel()
	own := waiting(news.StateInReview)
	own.SubmittedBy = &yk
	s, _, m := newSender(t, waiting(news.StateInReview), waiting(""), nil, own, waiting(news.StateInReview))
	if err := s.NewsNotice(t.Context(), "k", batch(news.NoticeApprovalRequested, news.AudienceApprovers, nil, 5)); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 1 || m.calls[0].vars["Count"] != 2 || len(m.calls[0].vars["Items"].([]Item)) != 2 || m.calls[0].vars["Url"] != "https://panel.test/news/queue" {
		t.Fatalf("%+v", m.calls)
	}
	s, _, m = newSender(t, own)
	if err := s.NewsNotice(t.Context(), "k", batch(news.NoticeApprovalRequested, news.AudienceApprovers, nil, 1)); !errors.Is(err, news.ErrNothingToTell) || len(m.calls) != 0 {
		t.Fatalf("their own: %v %v", err, m.calls)
	}
	// Nor are they reminded of it.
	s, _, m = newSender(t, own)
	if err := s.NewsNotice(t.Context(), "k", batch(news.NoticeReminder, news.AudienceApprovers, nil, 1)); !errors.Is(err, news.ErrNothingToTell) || len(m.calls) != 0 {
		t.Fatalf("a reminder of their own: %v %v", err, m.calls)
	}
	// The digest tells of what happened, whoever did it, and names 20.
	many := make([]*news.NoticeNews, 25)
	for i := range many {
		many[i] = waiting("")
	}
	s, _, m = newSender(t, many...)
	if err := s.NewsNotice(t.Context(), "k", batch(news.NoticeRestricted, news.AudienceApprovers, nil, 25)); err != nil {
		t.Fatal(err)
	}
	if m.calls[0].vars["Count"] != 25 || len(m.calls[0].vars["Items"].([]Item)) != maxItems || m.calls[0].vars["Url"] != "https://panel.test/news" {
		t.Fatalf("digest %v", m.calls[0].vars)
	}
}

// A site's Leaders are asked while the version waits for YK, beside their own
// members' versions, and led to the queue: they do not read the News itself.
// Whoever submitted it is asked too when they lead that site.
func TestAnotherTeamsSite(t *testing.T) {
	t.Parallel()
	own := waiting(news.StateInReview)
	own.SubmittedBy = &leader
	s, _, m := newSender(t, own, waiting(news.StateInReview), waiting(""), waiting(news.StateLeaderReview))
	b := batch(news.NoticeReviewRequested, news.AudienceLeaders, &team, 4)
	b.Items[0].Decision, b.Items[2].Decision = news.NoticeForSite, news.NoticeForSite
	if err := s.NewsNotice(t.Context(), "k", b); err != nil {
		t.Fatal(err)
	}
	items := m.calls[0].vars["Items"].([]Item)
	if len(items) != 2 || items[0].Change != news.NoticeForSite || items[0].URL != "https://panel.test/news/queue" ||
		items[1].URL != "https://panel.test/news/"+b.Items[3].NewsID.String() {
		t.Fatalf("%+v", items)
	}
	s, _, m = newSender(t, waiting(news.StateInReview))
	b = batch(news.NoticeReminder, news.AudienceLeaders, &team, 1)
	b.Items[0].Decision = news.NoticeForSite
	if err := s.NewsNotice(t.Context(), "k", b); err != nil || m.calls[0].vars["Decision"] != news.StateInReview {
		t.Fatalf("reminded: %v %+v", err, m.calls)
	}
}

// A site that declined a version or took it off is no approval: the notice
// says so and never that the News is live, though the version went out.
func TestASiteTakingItOffIsNotLive(t *testing.T) {
	t.Parallel()
	for decision, live := range map[string]string{news.EventApproved: "yes", news.EventSurfaceRemoved: "", news.EventSurfaceDeclined: "", news.EventForwarded: ""} {
		n := waiting("")
		n.Live = true
		s, _, m := newSender(t, n)
		b := batch(news.NoticeDecided, news.AudiencePerson, nil, 1)
		b.PersonID, b.Items[0].Decision = &leader, decision
		if err := s.NewsNotice(t.Context(), "k", b); err != nil {
			t.Fatal(err)
		}
		if vars := m.calls[0].vars; vars["Decision"] != decision || vars["Live"] != live {
			t.Errorf("%s: %v", decision, vars)
		}
	}
}

// One person's failure does not keep the others from being told; the batch is
// tried again under the same keys. A used key is a notice that went; a
// refusal of everyone ends it. Keycloak out of reach tells nobody.
func TestAnswers(t *testing.T) {
	t.Parallel()
	second := uuid.New()
	send := func(first, other error) (error, []call) {
		s, c, m := newSender(t, waiting(news.StateInReview))
		c.members["/UYELER/YK"] = []uuid.UUID{yk, second}
		m.answer[yk], m.answer[second] = first, other
		return s.NewsNotice(t.Context(), "k", batch(news.NoticeApprovalRequested, news.AudienceApprovers, nil, 1)), m.calls
	}
	refused := &mail.SendError{Status: http.StatusBadRequest}
	unknown := &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "notification.type_unknown"}
	reused := &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "notification.idempotency_key_reused"}
	if err, calls := send(&mail.SendError{Status: 503}, nil); err == nil || len(calls) != 2 || errors.Is(err, news.ErrNoticeRefused) {
		t.Errorf("one failed: %v, %d calls", err, len(calls))
	}
	if err, _ := send(unknown, unknown); err == nil || errors.Is(err, news.ErrNoticeRefused) {
		t.Errorf("a type not seeded yet: %v", err)
	}
	if err, _ := send(reused, nil); err != nil {
		t.Errorf("a used key: %v", err)
	}
	if err, _ := send(refused, nil); err != nil {
		t.Errorf("one refused: %v", err)
	}
	if err, _ := send(refused, refused); !errors.Is(err, news.ErrNoticeRefused) {
		t.Errorf("all refused: %v", err)
	}
	s, c, m := newSender(t, waiting(news.StateInReview))
	c.down = true
	if err := s.NewsNotice(t.Context(), "k", batch(news.NoticeApprovalRequested, news.AudienceApprovers, nil, 1)); !errors.Is(err, errDown) || len(m.calls) != 0 {
		t.Errorf("Keycloak down: %v %s", err, fmt.Sprint(m.calls))
	}
}
