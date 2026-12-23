package problemreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestProblemReportImageIDs(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	for _, ids := range [][]uuid.UUID{nil, {}, {a}, {b, a}, {c, b, a}} {
		if !validMediaIDs(ids) {
			t.Fatal("valid image IDs rejected")
		}
	}
	for _, ids := range [][]uuid.UUID{{uuid.Nil}, {a, uuid.Nil}, {a, a}, {a, b, a}, {a, b, c, uuid.New()}} {
		if validMediaIDs(ids) {
			t.Fatal("invalid image IDs accepted")
		}
	}
	for _, body := range []string{`{"mediaIds":null}`, `{"mediaIds":["invalid"]}`, `{"mediaIds":[],"mediaIds":[]}`} {
		var in Input
		if err := json.Unmarshal([]byte(body), &in); err == nil {
			t.Fatal("malformed mediaIds accepted")
		}
	}
	r := Report{MediaIDs: []uuid.UUID{a}}
	for _, result := range []any{r, TeamDetail{Report: r}} {
		data, err := json.Marshal(result)
		if err != nil || strings.Contains(string(data), a.String()) || strings.Contains(strings.ToLower(string(data)), "mediaids") {
			t.Fatal("internal image IDs exposed")
		}
	}
}

func TestProblemReportImageReadiness(t *testing.T) {
	ctx := t.Context()
	p := authz.Principal{ID: uuid.NewString()}
	apps := owners{"skyapp": uuid.New()}
	st := &capture{}
	in := Input{App: "skyapp", Kind: "bug", Description: "Uygulama açılmıyor.", MediaIDs: []uuid.UUID{uuid.New()}}
	for _, svc := range []*Service{
		nil, NewService(st, apps),
		NewServiceWithImages(nil, apps), NewServiceWithImages((*capture)(nil), apps),
		NewServiceWithImages(st, nil), NewServiceWithImages(st, owners(nil)),
	} {
		if svc.ImagesEnabled() {
			t.Fatal("incomplete submission enabled")
		}
		_, err := svc.Create(ctx, p, in, "")
		var invalid *InvalidError
		if !errors.As(err, &invalid) || !slices.Equal(invalid.Fields, []string{"mediaIds"}) || st.reporter != uuid.Nil {
			t.Fatal("incomplete service accepted images")
		}
	}
	if !NewServiceWithImages(st, apps).ImagesEnabled() {
		t.Fatal("submission unavailable")
	}

	dir := &reportDirectory{}
	auth := func(owners Owners, people PrincipalSource, teams TeamAccessSource) *Authorizer {
		return NewAuthorizer(owners, people, teams, authz.DefaultPolicy())
	}
	store, az, reader := &imageReadStore{}, auth(apps, dir, dir), &imageReader{}
	for _, svc := range []*TeamService{
		nil, NewTeamService(store, az),
		NewTeamServiceWithImages(nil, az, reader),
		NewTeamServiceWithImages((*imageReadStore)(nil), az, reader),
		NewTeamServiceWithImages(&teamReadStore{}, az, reader),
		NewTeamServiceWithImages(store, nil, reader),
		NewTeamServiceWithImages(store, auth(owners(nil), dir, dir), reader),
		NewTeamServiceWithImages(store, auth(apps, (*reportDirectory)(nil), dir), reader),
		NewTeamServiceWithImages(store, auth(apps, dir, (*reportDirectory)(nil)), reader),
		NewTeamServiceWithImages(store, az, nil),
		NewTeamServiceWithImages(store, az, (*imageReader)(nil)),
	} {
		if svc.ImagesEnabled() {
			t.Fatal("incomplete reader enabled")
		}
		if _, err := svc.ImageLinks(ctx, p, uuid.New()); err != media.ErrPrivateMediaDisabled {
			t.Fatal("incomplete link service")
		}
		if _, err := svc.OpenImage(ctx, p, uuid.New(), uuid.New(), "", ""); err != media.ErrPrivateMediaDisabled {
			t.Fatal("incomplete content service")
		}
	}
	if !NewTeamServiceWithImages(store, az, reader).ImagesEnabled() {
		t.Fatal("reader unavailable")
	}
}

func TestProblemReportImageSubmission(t *testing.T) {
	ctx := t.Context()
	p := authz.Principal{ID: uuid.NewString()}
	store := &capture{}
	apps := owners{"skyapp": uuid.New()}
	off, on := NewService(store, apps), NewServiceWithImages(store, apps)
	in := Input{App: "skyapp", Kind: "bug", Description: "Uygulama açılmıyor."}
	if _, err := off.Create(ctx, p, in, "key"); err != nil {
		t.Fatal(err)
	}
	key := bytes.Clone(store.hash)
	in.MediaIDs = []uuid.UUID{}
	if _, err := off.Create(ctx, p, in, "key"); err != nil || !bytes.Equal(key, store.hash) {
		t.Fatal("empty attachment list changed a text report")
	}
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	reject := func(s *Service, ids []uuid.UUID) {
		t.Helper()
		store.reporter = uuid.Nil
		in.MediaIDs = ids
		_, err := s.Create(ctx, p, in, "key")
		var invalid *InvalidError
		if !errors.As(err, &invalid) || !slices.Equal(invalid.Fields, []string{"mediaIds"}) || store.reporter != uuid.Nil {
			t.Fatal("invalid images reached storage")
		}
	}
	reject(off, []uuid.UUID{a})
	reject(on, []uuid.UUID{uuid.Nil})
	reject(on, []uuid.UUID{a, b, a})
	reject(on, []uuid.UUID{a, b, c, uuid.New()})
	in.MediaIDs = []uuid.UUID{b, a, c}
	if _, err := on.Create(ctx, p, in, " key "); err != nil {
		t.Fatal(err)
	}
	in.MediaIDs[0] = uuid.Nil
	if !slices.Equal(store.input.MediaIDs, []uuid.UUID{b, a, c}) || !bytes.Equal(key, store.hash) {
		t.Fatal("order or request key changed")
	}
}

type imageReadStore struct {
	teamReadStore
	report uuid.UUID
	images []uuid.UUID
	err    error
}

func (s *imageReadStore) reportImages(_ context.Context, id uuid.UUID, ref reportRef) ([]uuid.UUID, error) {
	if id != s.report || ref != s.ref {
		return nil, ErrNotFound
	}
	return s.images, s.err
}

type imageReader struct {
	issued, opened [][3]uuid.UUID
	fail           uuid.UUID
}

func (m *imageReader) IssueProblemReportImageLink(_ context.Context, report, id, person uuid.UUID) (media.ReadLink, error) {
	m.issued = append(m.issued, [3]uuid.UUID{report, id, person})
	if id == m.fail {
		return media.ReadLink{}, media.ErrMediaScanning
	}
	return media.ReadLink{URL: "test"}, nil
}

func (m *imageReader) OpenProblemReportImage(_ context.Context, report, id, person uuid.UUID, token, ip string) (media.Content, error) {
	m.opened = append(m.opened, [3]uuid.UUID{report, id, person})
	if token != "test" || ip != "test" {
		return media.Content{}, media.ErrLinkInvalid
	}
	return media.Content{}, nil
}

func TestProblemReportImageAccess(t *testing.T) {
	ctx := t.Context()
	id, team, report, a, b := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	p := authz.Principal{ID: id.String(), Groups: []string{"/ADMIN"}}
	st := &imageReadStore{report: report, images: []uuid.UUID{b, a}}
	st.ref = reportRef{app: "skyapp", team: team, reporter: uuid.New()}
	apps := owners{"skyapp": team}
	dir := &reportDirectory{current: authz.Principal{ID: p.ID}}
	az := NewAuthorizer(apps, dir, dir, authz.DefaultPolicy())
	reader := &imageReader{}
	s := NewTeamServiceWithImages(st, az, reader)
	open := func(who authz.Principal, r, image uuid.UUID) error {
		_, err := s.OpenImage(ctx, who, r, image, "test", "test")
		return err
	}
	deny := func(who authz.Principal, want error) {
		t.Helper()
		issued, opened := len(reader.issued), len(reader.opened)
		if links, err := s.ImageLinks(ctx, who, report); !errors.Is(err, want) || links != nil {
			t.Fatalf("links: %v, want %v", err, want)
		}
		if err := open(who, report, a); !errors.Is(err, want) {
			t.Fatalf("content: %v, want %v", err, want)
		}
		if issued != len(reader.issued) || opened != len(reader.opened) {
			t.Fatal("unauthorized media call")
		}
	}
	deny(p, ErrForbidden)
	for _, group := range []string{"/YK", "/ADMIN", "/DK"} {
		dir.current.Groups = []string{group}
		links, err := s.ImageLinks(ctx, p, report)
		if err != nil || len(links) != 2 || open(p, report, a) != nil {
			t.Fatalf("read denied for %s", group)
		}
		if !slices.Equal(reader.issued, [][3]uuid.UUID{{report, b, id}, {report, a, id}}) || !slices.Equal(reader.opened, [][3]uuid.UUID{{report, a, id}}) {
			t.Fatal("wrong binding")
		}
		reader.issued, reader.opened = nil, nil
	}
	for _, bad := range []authz.Principal{{}, {ID: user.DeletedSubject.String()}, {ID: p.ID, ServiceAccount: true}, {ID: p.ID, Product: "service"}} {
		deny(bad, ErrForbidden)
	}
	dir.current.ID = uuid.NewString()
	deny(p, ErrForbidden)
	dir.current.ID = p.ID
	dir.personErr = identity.ErrPrincipalUnavailable
	deny(p, ErrUnavailable)
	dir.personErr = nil
	// Reassigning the app never gives the new Team the old screenshots.
	// YK, ADMIN and DK keep them whichever Team owned the report.
	apps["skyapp"] = uuid.New()
	if links, err := s.ImageLinks(ctx, p, report); err != nil || len(links) != 2 || open(p, report, a) != nil {
		t.Fatal("DK lost the images of a reassigned app")
	}
	reader.issued, reader.opened = nil, nil
	dir.current.Groups, dir.member = []string{"/UYELER"}, true
	deny(p, ErrForbidden)
	st.ref.reporter = id
	dir.current.Groups = nil
	if err := open(p, report, a); err != nil {
		t.Fatal("reporter lost their own image")
	}
	if _, err := s.Detail(ctx, p, report); err != nil {
		t.Fatal("reporter lost their own detail")
	}
	st.ref.app = "another"
	if links, err := s.ImageLinks(ctx, p, report); err != nil || len(links) != 0 || open(p, report, a) != ErrNotFound {
		t.Fatal("cross-app image")
	}
	st.ref.app = "skyapp"
	if err := open(p, uuid.New(), a); err != ErrNotFound {
		t.Fatal("wrong report")
	}
	if err := open(p, report, uuid.New()); err != ErrNotFound {
		t.Fatal("wrong image")
	}
	st.images = []uuid.UUID{b}
	if err := open(p, report, a); err != ErrNotFound || len(reader.opened) != 1 {
		t.Fatal("detached image reached media")
	}
	st.images = []uuid.UUID{b, a}
	if _, err := s.OpenImage(ctx, p, report, a, "invalid", "test"); err != media.ErrLinkInvalid {
		t.Fatal("invalid link")
	}
	reader.fail = a
	if links, err := s.ImageLinks(ctx, p, report); links != nil || err != media.ErrMediaScanning {
		t.Fatal("partial response")
	}
	st.images = nil
	if links, err := s.ImageLinks(ctx, p, report); links == nil || len(links) != 0 || err != nil {
		t.Fatal("no screenshots")
	}
	st.err = ErrNotFound
	deny(p, ErrNotFound)
	st.err = nil
	st.images = []uuid.UUID{a, a}
	deny(p, ErrUnavailable)
	s = NewTeamService(st, az)
	deny(p, media.ErrPrivateMediaDisabled)
}

// Reuse the same session and link while changing the actual Team setting.
func TestProblemReportImageRevocation(t *testing.T) {
	ctx := t.Context()
	id, report, image := uuid.New(), uuid.New(), uuid.New()
	const path = "/UYELER/ARGE/MOBILAB"
	dir := identity.NewMemory()
	dir.PutUser(identity.Person{ID: id})
	var group identity.Group
	for _, name := range []string{"/UYELER", "/UYELER/ARGE", path} {
		group = identity.Group{ID: uuid.NewString(), Name: name[strings.LastIndex(name, "/")+1:], Path: name}
		dir.PutGroup(group)
	}
	if err := dir.AddMember(ctx, group.ID, id); err != nil {
		t.Fatal(err)
	}
	token := authz.Principal{ID: id.String(), Groups: []string{path + "/LIDERLER"}}
	people := &reportDirectory{current: authz.Principal{ID: id.String()}}
	team := uuid.MustParse(group.ID)
	policy := authz.DefaultPolicy()
	teams := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	az := NewAuthorizer(owners{"skyapp": team}, people, teams, policy)
	st := &imageReadStore{report: report, images: []uuid.UUID{image}}
	st.ref = reportRef{app: "skyapp", team: team, reporter: uuid.New()}
	reader := &imageReader{}
	s := NewTeamServiceWithImages(st, az, reader)
	scope := func(value string) {
		group.Attributes = map[string]string{identity.TeamAttrProblemReportAccess: value}
		dir.PutGroup(group)
	}
	scope(identity.ProblemReportMembers)
	links, err := s.ImageLinks(ctx, token, report)
	if err != nil || len(links) != 1 {
		t.Fatalf("members setting: %v", err)
	}
	open := func() error {
		_, err := s.OpenImage(ctx, token, report, image, links[0].URL, "test")
		return err
	}
	if err := open(); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{identity.ProblemReportLeaders, "", "invalid"} {
		scope(value)
		if err := open(); err != ErrForbidden {
			t.Fatal("stale link opened")
		}
		if _, err := s.ImageLinks(ctx, token, report); err != ErrForbidden {
			t.Fatal("fresh link issued")
		}
	}
	scope(identity.ProblemReportMembers)
	if err := dir.RemoveMember(ctx, group.ID, id); err != nil {
		t.Fatal(err)
	}
	if err := open(); err != ErrForbidden || len(reader.opened) != 1 || len(reader.issued) != 1 {
		t.Fatal("removed member reached private media")
	}
}
