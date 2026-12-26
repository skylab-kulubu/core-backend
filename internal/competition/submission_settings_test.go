package competition_test

import (
	"errors"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// submissionsOver is the service with no store of submissions: what is
// refused before anything is read.
func submissionsOver(t *testing.T) (*competition.Submissions, competition.Competition) {
	t.Helper()
	f := newFixture(t, memoryStore)
	return competition.NewSubmissions(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), nil,
		competition.SubmissionMedia{Types: []string{"application/pdf", "application/zip"}}), f.create(t)
}

func TestSubmissionSettingsAreCheckedFirst(t *testing.T) {
	t.Parallel()
	subs, c := submissionsOver(t)
	closes := time.Now().Add(time.Hour)
	for want, change := range map[competition.InvalidReason]func(*competition.SubmissionSettingsInput){
		competition.ErrSubmissionWindow:   func(in *competition.SubmissionSettingsInput) { in.OpensAt = &closes },
		competition.ErrSubmissionTakes:    func(in *competition.SubmissionSettingsInput) { in.AcceptsLinks, in.AcceptsFiles = false, false },
		competition.ErrSubmissionFiles:    func(in *competition.SubmissionSettingsInput) { in.MaxFiles = competition.MaxSubmissionFiles + 1 },
		competition.ErrSubmissionFileSize: func(in *competition.SubmissionSettingsInput) { in.MaxFileMiB = competition.MaxSubmissionFileMiB + 1 },
		competition.ErrSubmissionTypes:    func(in *competition.SubmissionSettingsInput) { in.FileTypes = []string{"text/html"} },
	} {
		in := competition.SubmissionSettingsInput{ClosesAt: closes, AcceptsLinks: true, AcceptsFiles: true, MaxFiles: 1, MaxFileMiB: 1, FileTypes: []string{"application/zip"}}
		change(&in)
		if _, err := subs.SetSettings(t.Context(), agcLeader, c.ID, c.Stages[0].ID, in); !errors.Is(err, want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	for _, in := range []competition.SubmissionSettingsInput{
		{AcceptsLinks: true},
		{ClosesAt: closes, AcceptsFiles: true, MaxFiles: 1, MaxFileMiB: 1},
	} {
		if _, err := subs.SetSettings(t.Context(), agcLeader, c.ID, c.Stages[0].ID, in); !errors.Is(err, competition.ErrInvalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
}

// A Stage's limits stay within what the Media purpose takes.
func TestSubmissionLimitsAreThePurposes(t *testing.T) {
	t.Parallel()
	catalogue, err := media.LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	purpose, ok := catalogue.Lookup(media.PurposeCompetitionSubmission)
	if !ok || purpose.MaxBytes != competition.MaxSubmissionFileMiB<<20 {
		t.Fatalf("the purpose takes %d bytes, a Stage %d MiB", purpose.MaxBytes, competition.MaxSubmissionFileMiB)
	}
}
