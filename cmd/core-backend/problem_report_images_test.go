package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

// The switch defaults to off, and is never on without PROBLEM_REPORTS.
func TestProblemReportImagesFromEnv(t *testing.T) {
	for _, tc := range []struct {
		value       string
		reports     bool
		want, fails bool
		logged      string
	}{
		{"", true, false, false, ""},
		{"off", true, false, false, ""},
		{"on", true, true, false, ""},
		{"on", false, false, false, "problem report images: off (PROBLEM_REPORTS is off)"},
		{"", false, false, false, ""},
		{"yes", true, false, true, ""},
		{"ON", true, false, true, ""},
	} {
		var logged string
		got, err := problemReportImagesFromEnv(func(name string) string {
			if name == "PROBLEM_REPORT_IMAGES" {
				return tc.value
			}
			return ""
		}, tc.reports, func(format string, args ...any) { logged = fmt.Sprintf(format, args...) })
		if got != tc.want || (err != nil) != tc.fails || logged != tc.logged {
			t.Errorf("%q with reports %v: %v, %v, logged %q", tc.value, tc.reports, got, err, logged)
		}
	}
}

// The startup line names what keeps the screenshot routes off: the
// routes' own decision (httpx.ProblemReportImageRoutes), never a guess.
func TestProblemReportImagesState(t *testing.T) {
	reader := errors.New("the team report reader is not ready: it needs the directory's team reads")
	for _, tc := range []struct {
		routes error
		want   string
	}{
		{nil, "problem report images: on"},
		{media.ErrPrivateMediaDisabled, "problem report images: on, but not served: private media is off (" + media.PrivateEnabledEnv + ")"},
		{media.ErrPurposeNeedsScanner, "problem report images: on, but not served: no malware scanner (" + media.ClamAVAddrEnv + ")"},
		{reader, "problem report images: on, but not served: " + reader.Error()},
	} {
		if got := problemReportImagesState(tc.routes); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

// The uploader check waits for the identity service and refuses before it.
func TestReportPeopleBeforeTheDirectory(t *testing.T) {
	people := &reportPeople{}
	id := uuid.New()
	if _, err := people.PrincipalFor(t.Context(), id); !errors.Is(err, identity.ErrPrincipalUnavailable) {
		t.Fatalf("before the directory: %v", err)
	}
	people.src = fixedPeople{}
	if p, err := people.PrincipalFor(t.Context(), id); err != nil || p.ID != id.String() {
		t.Fatalf("with the directory: %+v %v", p, err)
	}
}

type fixedPeople struct{}

func (fixedPeople) PrincipalFor(_ context.Context, id uuid.UUID) (authz.Principal, error) {
	return authz.Principal{ID: id.String()}, nil
}

type fixedOwner struct{}

func (fixedOwner) ProblemReportOwner(context.Context, string) (uuid.UUID, error) {
	return uuid.New(), nil
}

type fixedTeams struct{}

func (fixedTeams) ProblemReportTeamAccess(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return false, nil
}

// unusedImages stands for the media service; nothing here calls it.
type unusedImages struct{ media.ProblemReportImages }

// Off, the services are the ones of PROBLEM_REPORTS alone: no screenshot is
// accepted or read. On, both take screenshots through the given media service.
func TestProblemReportServices(t *testing.T) {
	store := problemreport.NewPostgresStore(nil)
	access := problemreport.NewAuthorizer(fixedOwner{}, fixedPeople{}, fixedTeams{}, authz.DefaultPolicy())
	personal, teams := problemReportServices(store, fixedOwner{}, access, nil)
	if personal == nil || teams == nil || personal.ImagesEnabled() || teams.ImagesEnabled() {
		t.Fatal("images without the switch")
	}
	personal, teams = problemReportServices(store, fixedOwner{}, access, unusedImages{})
	if !personal.ImagesEnabled() || !teams.ImagesEnabled() {
		t.Fatal("images off with the switch on")
	}
}
