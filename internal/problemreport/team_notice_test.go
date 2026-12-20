package problemreport

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

type fixedLeaders []uuid.UUID

func (l fixedLeaders) ProblemReportLeaderIDs(context.Context, string, uuid.UUID) ([]uuid.UUID, error) {
	return l, nil
}

// The panel has no problem report page yet: team notices cannot be on.
func TestTeamNoticePanelURLWaitsForThePanelPage(t *testing.T) {
	if TeamNoticePanelPath != "" {
		t.Skip("the panel page is set")
	}
	if got, err := TeamNoticePanelURL("https://admin.example.test"); err == nil || got != "" {
		t.Fatal("a team notice link without the panel's page")
	}
}

func TestTeamNoticePanelURL(t *testing.T) {
	for _, origin := range []string{"https://admin.example.test", "https://admin.example.test/", " https://admin.example.test ", "http://localhost:3000"} {
		if got, err := teamNoticePanelURL(origin, "/reports"); err != nil || got[len(got)-len("/reports"):] != "/reports" {
			t.Errorf("%q: %q %v", origin, got, err)
		}
	}
	for _, origin := range []string{"", "admin.example.test", "http://admin.example.test", "https://admin.example.test/panel",
		"https://user@admin.example.test", "https://admin.example.test?x=1", "https://admin.example.test#x"} {
		if _, err := teamNoticePanelURL(origin, "/reports"); err == nil {
			t.Errorf("%q accepted", origin)
		}
	}
	for _, path := range []string{"", "reports", "/reports?x=1", "/reports#x"} {
		if _, err := teamNoticePanelURL("https://admin.example.test", path); err == nil {
			t.Errorf("path %q accepted", path)
		}
	}
}

func TestNewTeamNoticeMailerNeedsEverything(t *testing.T) {
	store := NewPostgresStore(&pgxpool.Pool{})
	sky := &mail.SkyNotify{BaseURL: "https://notify.example.test", Tokens: mail.StaticToken("t"), HTTP: &http.Client{}}
	leaders := fixedLeaders{uuid.New()}
	const panel = "https://admin.example.test/reports"
	apps := []string{"skyapp"}
	if d, err := NewTeamNoticeMailer(store, leaders, sky, panel, apps); err != nil || d == nil {
		t.Fatalf("complete: %v", err)
	}
	missing := &mail.SkyNotify{URLMissing: true, Tokens: mail.StaticToken("t"), HTTP: &http.Client{}}
	for name, build := range map[string]func() error{
		"store":   func() error { _, err := NewTeamNoticeMailer(nil, leaders, sky, panel, apps); return err },
		"leaders": func() error { _, err := NewTeamNoticeMailer(store, nil, sky, panel, apps); return err },
		"sky":     func() error { _, err := NewTeamNoticeMailer(store, leaders, nil, panel, apps); return err },
		"url":     func() error { _, err := NewTeamNoticeMailer(store, leaders, missing, panel, apps); return err },
		"panel":   func() error { _, err := NewTeamNoticeMailer(store, leaders, sky, " ", apps); return err },
		"apps":    func() error { _, err := NewTeamNoticeMailer(store, leaders, sky, panel, nil); return err },
		"name": func() error {
			_, err := NewTeamNoticeMailer(store, leaders, sky, panel, []string{"skyapp", "unnamed"})
			return err
		},
	} {
		if build() == nil {
			t.Errorf("built without %s", name)
		}
	}
}

// Every app of the embedded register has a name for its notices, or each
// of its notices would be skipped.
func TestEveryRegisteredAppHasANoticeName(t *testing.T) {
	apps, err := identity.LoadProblemReportApps(identity.NewMemory())
	if err != nil {
		t.Fatal(err)
	}
	keys := apps.ProblemReportAppKeys()
	if err := checkAppNames(keys); err != nil {
		t.Fatal(err)
	}
	for app := range appNames {
		if !slices.Contains(keys, app) {
			t.Errorf("%s is named but not in config/problem-report-apps.json", app)
		}
	}
}
