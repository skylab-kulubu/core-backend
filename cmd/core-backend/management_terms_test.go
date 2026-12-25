package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type termsRunner struct {
	run  membershipterm.Run
	err  error
	opts membershipterm.RunOptions
}

func (r *termsRunner) Run(_ context.Context, opts membershipterm.RunOptions) (membershipterm.Run, error) {
	r.opts = opts
	return r.run, r.err
}

// The dry run says, as numbers, what apply would write before anything is
// written.
func TestManagementTermsCommandPrintsCounts(t *testing.T) {
	t.Parallel()
	runner := &termsRunner{run: membershipterm.Run{Mode: membershipterm.ModeDryRun, SeasonFound: true, Backfilled: 23, Ended: 1, Mails: 0, Weekly: membershipterm.WeeklyNotDue, Status: "ok"}}
	var out bytes.Buffer
	if code := managementTermsCommand(context.Background(), runner, membershipterm.ModeDryRun, &out); code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if runner.opts.Mode != membershipterm.ModeDryRun || runner.opts.Trigger != membershipterm.TriggerCLI || runner.opts.OnlyIfDue {
		t.Fatalf("options %+v", runner.opts)
	}
	text := out.String()
	for _, want := range []string{"terms added (memberships without one, would write)  23", "terms ended (membership gone)", "status"} {
		if !strings.Contains(text, want) {
			t.Fatalf("output lacks %q:\n%s", want, text)
		}
	}

	locked := &termsRunner{err: membershipterm.ErrLocked}
	if code := managementTermsCommand(context.Background(), locked, membershipterm.ModeApply, &out); code != managementTermsExitLocked {
		t.Fatalf("locked exit %d", code)
	}
	failed := &termsRunner{run: membershipterm.Run{Status: "failed", ErrorCode: "warn_failed"}, err: errors.New("x")}
	out.Reset()
	if code := managementTermsCommand(context.Background(), failed, membershipterm.ModeApply, &out); code != 1 || !strings.Contains(out.String(), "warn_failed") {
		t.Fatalf("failed exit %d\n%s", code, out.String())
	}
}

// --apply needs the mode to be apply: terms written while the job is off
// would not be kept.
func TestManagementTermsCommandApplyNeedsTheMode(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	env := map[string]string{"MANAGEMENT_TERMS_MODE": "dry-run"}
	if code := runManagementTerms([]string{"--apply"}, func(k string) string { return env[k] }, &out); code != 2 || !strings.Contains(out.String(), "MANAGEMENT_TERMS_MODE=apply") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	out.Reset()
	if code := runManagementTerms([]string{"extra"}, func(string) string { return "" }, &out); code != 2 {
		t.Fatalf("an argument: exit %d", code)
	}
	out.Reset()
	if code := runManagementTerms(nil, func(k string) string { return map[string]string{"MANAGEMENT_TERMS_MODE": "on"}[k] }, &out); code != 2 {
		t.Fatalf("a bad mode: exit %d", code)
	}
	out.Reset()
	if code := runManagementTerms(nil, func(k string) string { return map[string]string{"MANAGEMENT_TERMS_AUTO_REMOVE": "yes"}[k] }, &out); code != 2 ||
		!strings.Contains(out.String(), "MANAGEMENT_TERMS_AUTO_REMOVE") {
		t.Fatalf("a bad removal: exit %d\n%s", code, out.String())
	}
}

// The removal's lines: none named while off, the count of those due in a
// dry run (the command takes nobody out), those taken out in apply.
func TestManagementTermsCommandPrintsTheRemoval(t *testing.T) {
	t.Parallel()
	for removal, want := range map[membershipterm.Mode][2]string{
		"":                        {"removal (MANAGEMENT_TERMS_AUTO_REMOVE)", "off"},
		membershipterm.ModeDryRun: {"holders due to be taken out (30 days past the end; the schedule does it)", "4"},
		membershipterm.ModeApply:  {"holders taken out (30 days past the end)", "4"},
	} {
		runner := &termsRunner{run: membershipterm.Run{Removal: removal, Removed: 4, Status: "ok"}}
		var out bytes.Buffer
		if code := managementTermsCommand(context.Background(), runner, membershipterm.ModeDryRun, &out); code != 0 {
			t.Fatalf("%q: exit %d", removal, code)
		}
		found := false
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.HasPrefix(line, want[0]) && strings.HasSuffix(strings.TrimSpace(line), want[1]) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%q: no line %q … %q\n%s", removal, want[0], want[1], out.String())
		}
	}
}

// MANAGEMENT_TERMS_AUTO_REMOVE: off unless it says dry-run or apply; any
// other value stops core.
func TestManagementTermsAutoRemoveFromEnv(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]membershipterm.Mode{"": membershipterm.ModeOff, "off": membershipterm.ModeOff, " dry-run ": membershipterm.ModeDryRun, "apply": membershipterm.ModeApply} {
		got, err := membershipterm.AutoRemoveFromEnv(func(k string) string { return map[string]string{"MANAGEMENT_TERMS_AUTO_REMOVE": raw}[k] })
		if err != nil || got != want {
			t.Fatalf("%q: %s %v", raw, got, err)
		}
	}
	if _, err := membershipterm.AutoRemoveFromEnv(func(string) string { return "on" }); err == nil {
		t.Fatal("on was taken")
	}
	deps := managementTermsDeps{dir: identity.NewMemory(), seasons: season.NewMemoryStore(), users: user.NewMemoryStore(), audit: teamaudit.NewMemory()}
	var logged []string
	// The terms off: nothing starts (no job, no mail worker), and the
	// removal's apply is said to take nobody out.
	terms, err := startManagementTerms(context.Background(), func(k string) string {
		return map[string]string{"MANAGEMENT_TERMS_AUTO_REMOVE": "apply"}[k]
	}, deps, func(string, <-chan struct{}) {}, func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	if err != nil || terms.AutoRemove() != membershipterm.ModeApply {
		t.Fatalf("started %v %v", terms, err)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.Contains(line, "WARN MANAGEMENT_TERMS_AUTO_REMOVE=apply takes nobody out")
	}) {
		t.Fatalf("log %v", logged)
	}
}

// SKYNOTIFY_MANAGEMENT_TERM_TEMPLATE_KEY: unset takes the seeded key, empty
// turns the mails off.
func TestManagementTermKeyFromEnv(t *testing.T) {
	t.Parallel()
	sky := &mail.SkyNotify{}
	membershipTemplateKeys(sky, func(string) (string, bool) { return "", false })
	if sky.ManagementTermTemplateKey != "club.management-term" || !sky.ManagementTermConfigured() {
		t.Fatalf("default %q", sky.ManagementTermTemplateKey)
	}
	membershipTemplateKeys(sky, func(name string) (string, bool) { return "", name == "SKYNOTIFY_MANAGEMENT_TERM_TEMPLATE_KEY" })
	if sky.ManagementTermConfigured() {
		t.Fatal("an empty key is on")
	}
}

// Only apply hears of the membership routes' adds: off and dry-run join no
// notifier, so an add reads no Group for the terms.
func TestManagementTermsNotifyOnlyInApply(t *testing.T) {
	t.Parallel()
	deps := managementTermsDeps{dir: identity.NewMemory(), seasons: season.NewMemoryStore(), users: user.NewMemoryStore(), audit: teamaudit.NewMemory()}
	for mode, want := range map[membershipterm.Mode]bool{membershipterm.ModeOff: false, membershipterm.ModeDryRun: false, membershipterm.ModeApply: true} {
		terms, err := newManagementTerms(mode, membershipterm.ModeOff, false, deps, t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		if got := managementTermsNotifier(terms); (got != nil) != want {
			t.Fatalf("%s: notifier %v", mode, got)
		}
	}
	if managementTermsNotifier(nil) != nil {
		t.Fatal("a nil service notifies")
	}
}

// MEMBERSHIP_NOTIFICATION reaches the terms' mails: on they are posted as
// Notifications, off by address.
func TestManagementTermMailsFollowTheSwitch(t *testing.T) {
	t.Parallel()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: "yk", Name: "YK", Path: "/UYELER/YK"})
	ada := uuid.New()
	dir.PutUser(identity.Person{ID: ada, Email: "ada@example.test", FirstName: "Ada", LastName: "Lovelace"})
	for notify, want := range map[bool]string{true: "/v1/notifications", false: "/v1/mail_tasks/single"} {
		terms, err := newManagementTerms(membershipterm.ModeApply, membershipterm.ModeOff, false, managementTermsDeps{
			pool: pool, dir: dir, seasons: season.NewMemoryStore(), users: user.NewMemoryStore(), audit: teamaudit.NewMemory(), notify: notify,
			sky: &mail.SkyNotify{BaseURL: srv.URL, HTTP: srv.Client(), Tokens: mail.StaticToken("t"), ManagementTermTemplateKey: mail.DefaultManagementTermTemplateKey},
		}, t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		if err := membershipterm.NewPostgresStore(pool).Enqueue(t.Context(), []membershipterm.Mail{{
			RecipientID: ada, Notice: membershipterm.NoticeWarning14d, GroupPath: "/UYELER/YK", OccurredAt: time.Now().Add(-time.Minute),
		}}); err != nil {
			t.Fatal(err)
		}
		paths = nil
		if _, err := terms.Pass(t.Context()); err != nil || !slices.Equal(paths, []string{want}) {
			t.Fatalf("notify %t: posted to %v, want %s: %v", notify, paths, want, err)
		}
	}
}
