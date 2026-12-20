package main

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

// problemReportImagesFromEnv reads PROBLEM_REPORT_IMAGES: whether problem
// reports take private screenshots (docs/problem-reports.md "Screenshots").
// It defaults to off and is on only together with PROBLEM_REPORTS. Off,
// every route and answer is the same as without the feature.
func problemReportImagesFromEnv(getenv func(string) string, reports bool, logf func(string, ...any)) (bool, error) {
	on, err := onOff(getenv, "PROBLEM_REPORT_IMAGES")
	if err != nil {
		return false, err
	}
	if on && !reports {
		logf("problem report images: off (PROBLEM_REPORTS is off)")
		return false, nil
	}
	return on, nil
}

// problemReportImagesState is the startup line with PROBLEM_REPORT_IMAGES
// on: whether screenshots are served and, when not, what is missing.
func problemReportImagesState(svc any, reader bool) string {
	ready, ok := svc.(interface{ ProblemReportImagesReadiness() error })
	var readiness error
	switch {
	case !ok:
		readiness = errors.New("the media service cannot take them")
	case !reader:
		readiness = errors.New("PROBLEM_REPORTS is off")
	default:
		readiness = ready.ProblemReportImagesReadiness()
	}
	switch {
	case readiness == nil:
		return "problem report images: on"
	case errors.Is(readiness, media.ErrPrivateMediaDisabled):
		return "problem report images: on, but not served: private media is off (" + media.PrivateEnabledEnv + ")"
	case errors.Is(readiness, media.ErrPurposeNeedsScanner):
		return "problem report images: on, but not served: no malware scanner (" + media.ClamAVAddrEnv + ")"
	default:
		return "problem report images: on, but not served: " + readiness.Error()
	}
}

// reportPeople asks the directory about a screenshot's uploader
// (media.ProblemReportPeople): the identity service once it is made, made
// after the media service. Before that, and without one, nobody uploads.
type reportPeople struct {
	src problemreport.PrincipalSource
}

func (r *reportPeople) PrincipalFor(ctx context.Context, id uuid.UUID) (authz.Principal, error) {
	if r.src == nil {
		return authz.Principal{}, identity.ErrPrincipalUnavailable
	}
	return r.src.PrincipalFor(ctx, id)
}

// problemReportServices are the personal and the team report services over
// one store. With images (PROBLEM_REPORT_IMAGES on) both take screenshots,
// and the team service reads them through the media service core already
// runs, never a second one. Without images they are the services of
// PROBLEM_REPORTS alone.
func problemReportServices(store *problemreport.PostgresStore, apps problemreport.Owners, access *problemreport.Authorizer,
	images media.ProblemReportImages) (*problemreport.Service, *problemreport.TeamService) {
	if images == nil {
		return problemreport.NewService(store, apps), problemreport.NewTeamService(store, access)
	}
	return problemreport.NewServiceWithImages(store, apps), problemreport.NewTeamServiceWithImages(store, access, images)
}
