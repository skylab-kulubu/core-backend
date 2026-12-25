package accessreview

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func at(day, clock string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", day+" "+clock, istanbul)
	if err != nil {
		panic(err)
	}
	return t
}

func TestCalendar(t *testing.T) {
	t.Parallel()
	yearly := Review{Kind: KindYearly, OpensAt: at("2027-05-31", "00:00"), ClosesAt: endOfDay(at("2027-06-30", "12:00"))}
	manual := Review{Kind: KindManual, OpensAt: at("2027-02-01", "00:00"), ClosesAt: endOfDay(at("2027-02-08", "12:00"))}
	short := Review{Kind: KindManual, OpensAt: at("2027-02-01", "11:00"), ClosesAt: endOfDay(at("2027-02-03", "12:00"))}
	for name, c := range map[string]struct {
		review Review
		opened time.Time
		last   Notice
		now    time.Time
		want   Notice
	}{
		"not at midnight":          {yearly, at("2027-05-31", "00:05"), "", at("2027-05-31", "08:59"), ""},
		"the first morning":        {yearly, at("2027-05-31", "00:05"), "", at("2027-05-31", "09:00"), NoticeOpened},
		"once":                     {yearly, at("2027-05-31", "00:05"), NoticeOpened, at("2027-06-15", "23:00"), ""},
		"14 days before":           {yearly, at("2027-05-31", "00:05"), NoticeOpened, at("2027-06-16", "09:00"), NoticeReminder},
		"7 days before":            {yearly, at("2027-05-31", "00:05"), NoticeReminder, at("2027-06-23", "09:00"), NoticeEscalated},
		"3 days before":            {yearly, at("2027-05-31", "00:05"), NoticeEscalated, at("2027-06-27", "09:00"), NoticeClosing},
		"several due":              {yearly, at("2027-05-31", "00:05"), NoticeOpened, at("2027-06-28", "10:00"), NoticeClosing},
		"nothing after the last":   {yearly, at("2027-05-31", "00:05"), NoticeClosing, at("2027-06-30", "23:00"), ""},
		"opened late":              {yearly, at("2027-06-20", "15:00"), "", at("2027-06-20", "15:00"), NoticeOpened},
		"no day that had passed":   {yearly, at("2027-06-20", "15:00"), NoticeOpened, at("2027-06-22", "12:00"), ""},
		"the next one goes":        {yearly, at("2027-06-20", "15:00"), NoticeOpened, at("2027-06-23", "09:00"), NoticeEscalated},
		"a manual one, halfway":    {manual, at("2027-02-01", "00:05"), NoticeOpened, at("2027-02-05", "09:00"), NoticeReminder},
		"three quarters":           {manual, at("2027-02-01", "00:05"), NoticeReminder, at("2027-02-07", "09:00"), NoticeEscalated},
		"its last day":             {manual, at("2027-02-01", "00:05"), NoticeEscalated, at("2027-02-08", "09:00"), NoticeClosing},
		"three days, halfway":      {short, at("2027-02-01", "11:00"), NoticeOpened, at("2027-02-02", "18:00"), NoticeReminder},
		"three days, the last day": {short, at("2027-02-01", "11:00"), NoticeReminder, at("2027-02-03", "09:30"), NoticeClosing},
	} {
		c.review.OpenedAt, c.review.LastNotice = &c.opened, c.last
		if got := c.review.noticeAt(c.now); got != c.want {
			t.Errorf("%s: %q, not %q", name, got, c.want)
		}
	}
}

func TestPanelPage(t *testing.T) {
	t.Parallel()
	for origin, want := range map[string]string{
		"": "", "https://panel.example": "https://panel.example/access-reviews", "https://panel.example/ ": "https://panel.example/access-reviews",
		"http://localhost:3000": "http://localhost:3000/access-reviews",
	} {
		if got, err := panelPage(origin); err != nil || got != want {
			t.Errorf("%q = %q %v", origin, got, err)
		}
	}
	for _, origin := range []string{"http://panel.example", "https://panel.example/x", "https://a@panel.example", "https://panel.example?x=1", "panel.example"} {
		if got, err := panelPage(origin); err == nil {
			t.Errorf("%q = %q", origin, got)
		}
	}
}

// In apply without SkyNotify people are taken out that no reviewer was
// mailed about: core says so as it starts.
func TestWarnsWithoutSkyNotify(t *testing.T) {
	t.Parallel()
	for mode, want := range map[Mode]bool{ModeOff: false, ModeDryRun: false, ModeApply: true} {
		var logged strings.Builder
		_, err := NewService(Config{Mode: mode, Store: NewPostgresStore(nil), Directory: identity.NewMemory(), Seasons: season.NewMemoryStore(),
			Accounts: user.NewMemoryStore(), Teams: (*identity.TeamDelegation)(nil), Rosters: teammail.DirectoryRosters{},
			Authz: authz.NewAuthorizer(authz.DefaultPolicy()), Mail: (*mail.SkyNotify)(nil),
			Logf: func(format string, args ...any) { fmt.Fprintf(&logged, format, args...) }})
		if err != nil || strings.Contains(logged.String(), "WARN SkyNotify") != want {
			t.Errorf("%s: %v %q", mode, err, logged.String())
		}
	}
}

func TestManagement(t *testing.T) {
	t.Parallel()
	rules := Rules{PrivilegedRoots: []string{"/ADMIN", "/UYELER/YK", "/UYELER/DK"}, LeaderSubgroups: []string{"LIDERLER"}}
	for path, want := range map[string]bool{
		"/UYELER/YK": true, "/UYELER/DK/X": true, "/UYELER/ARGE/WEBLAB/LIDERLER": true, "/UYELER/ARGE/WEBLAB": false, "/ADMIN": false,
		"/ROLLER/HABER": false,
	} {
		if got := rules.management(path); got != want {
			t.Errorf("%s = %v", path, got)
		}
	}
}

func TestSummarizeMarksWhatWaitedTwice(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	target := func(id uuid.UUID) Target { return Target{Scope: ScopeTeamMember, GroupID: &id} }
	counts := []targetProgress{{TargetCounts: TargetCounts{Target: target(a), Counts: Counts{Undecided: 1}}},
		{TargetCounts: TargetCounts{Target: target(b), Counts: Counts{Keep: 1}}}}
	got := summarize(counts, func(Target) bool { return true })
	if !got.Targets[0].UndecidedTwice || got.Targets[1].UndecidedTwice {
		t.Fatalf("%+v", got)
	}
}
