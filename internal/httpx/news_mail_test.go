package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const newsWeblab = "/UYELER/ARGE/WEBLAB"

// newsNotify is SkyNotify's News sends: one per key, whatever it is asked.
type newsNotify struct {
	mu sync.Mutex
	// refuse is every send's answer; lose answers nothing though the send was
	// taken.
	refuse *mail.NewsSendError
	lose   bool
	// pages: the sites have News pages, a summary goes as one.
	pages  bool
	tries  []string
	sends  map[string]mail.NewsSend
	ids    map[string]uuid.UUID
	status string
	// silent: a status is asked for and not answered.
	silent bool
	// scheduledAt, fireError, stopped and remaining are what a newer SkyNotify
	// says beside status.
	scheduledAt *time.Time
	fireError   *string
	stopped     *string
	remaining   *int64
	// waiting is how many a send has yet to go to; none says no counts, as a
	// SkyNotify without them.
	waiting int64
	none    bool
	asked   int
	tests   []newsTestMail
	// during runs inside a send, before it is answered.
	during func()
	// counted are the audiences asked about.
	counted []commpref.AudienceRequest
	// year is today's membership year; none unless a test sets it. yearErr is
	// the answer instead of it.
	year    commpref.AudienceYear
	yearErr error
}

type newsTestMail struct {
	email string
	vars  map[string]any
}

func newNewsNotify() *newsNotify {
	return &newsNotify{sends: map[string]mail.NewsSend{}, ids: map[string]uuid.UUID{}, status: "sending", waiting: 1}
}

func (f *newsNotify) SendNews(_ context.Context, key string, send mail.NewsSend) (mail.NewsSent, error) {
	f.mu.Lock()
	during := f.during
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tries = append(f.tries, key)
	if f.refuse != nil {
		return mail.NewsSent{}, f.refuse
	}
	if _, ok := f.ids[key]; !ok {
		f.ids[key], f.sends[key] = uuid.New(), send
	}
	if f.lose {
		return mail.NewsSent{}, &mail.NewsSendError{}
	}
	out := mail.NewsSent{ID: f.ids[key], Format: "full", Queued: 11, Failed: 1}
	if send.Format == "summary" && f.pages {
		out.Format = "summary"
	}
	out.Counts.Members, out.Counts.Total, out.Counts.AlreadyReceived = 14, 14, 2
	return out, nil
}

func (f *newsNotify) NewsSendStatus(_ context.Context, id uuid.UUID) (mail.NewsSendStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.silent {
		return mail.NewsSendStatus{}, &mail.NewsSendError{}
	}
	if !slices.Contains(slices.Collect(maps.Values(f.ids)), id) {
		return mail.NewsSendStatus{}, &mail.NewsSendError{SendError: mail.SendError{Status: 404}}
	}
	out := mail.NewsSendStatus{Status: f.status, ScheduledAt: f.scheduledAt, FireError: f.fireError, Stopped: f.stopped, Remaining: f.remaining}
	if !f.none {
		out.Recipients.Sent, out.Recipients.Processing = 10, f.waiting
	}
	return out, nil
}

func (f *newsNotify) SendNewsTest(_ context.Context, _, email, _ string, vars map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	f.tests = append(f.tests, newsTestMail{email, vars})
	return nil
}

func (f *newsNotify) Enabled() bool { return true }

func (f *newsNotify) CurrentYear(context.Context) (commpref.AudienceYear, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.currentYear()
}

func (f *newsNotify) currentYear() (commpref.AudienceYear, error) {
	if f.yearErr == nil && f.year.SeasonID == uuid.Nil {
		return commpref.AudienceYear{}, commpref.ErrYearNotSet
	}
	return f.year, f.yearErr
}

func (f *newsNotify) Resolve(_ context.Context, req commpref.AudienceRequest, _ uuid.UUID, _ int, _ bool) (commpref.AudiencePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counted = append(f.counted, req)
	if req.Type == commpref.AudienceYearMembers {
		year, err := f.currentYear()
		if err == nil && year.SeasonID != req.SeasonID {
			err = commpref.ErrYearChanged
		}
		if err != nil {
			return commpref.AudiencePage{}, err
		}
		return commpref.AudiencePage{Counts: commpref.AudienceCounts{Members: 5, Total: 5}, Skipped: commpref.AudienceSkipped{NoAccount: 3}, Year: &year}, nil
	}
	return commpref.AudiencePage{Counts: commpref.AudienceCounts{Members: 14, Total: 14}, Skipped: commpref.AudienceSkipped{NoEmail: 1}}, nil
}

func (f *newsNotify) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// refused is a refusal with SkyNotify's code.
func refused(status int, code string) *mail.NewsSendError {
	return &mail.NewsSendError{SendError: mail.SendError{Status: status, Code: code}}
}

func (e *newsEnv) mail() news.Mail {
	return news.Mail{Mailer: e.notify, Audiences: e.notify, Summary: e.notify.pages,
		People: teammail.DirectoryPeople{Directory: e.dir, Accounts: user.NewPostgresStore(e.pool)}}
}

// mailPass hands the e-mails over, the clock moved ahead by shift.
func (e *newsEnv) mailPass(shift time.Duration) news.MailReport {
	e.t.Helper()
	e.at(shift)
	return e.mailPassOf(e.service(nil))
}

func (e *newsEnv) mailPassOf(svc *news.Service) news.MailReport {
	e.t.Helper()
	report, err := svc.MailPass(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return report
}

// asksYear is the draft's e-mail request to a year's members.
func (e *newsEnv) asksYear(season uuid.UUID) string {
	return `"email":{"requested":true,"commercialContentAbsent":true,"audience":{"all":false,"teamIds":null,"yearMembers":true,"seasonId":"` + season.String() + `"}}`
}

// yearSubmitted is a News of the club's that asks to be e-mailed to today's
// members, waiting for YK.
func (e *newsEnv) yearSubmitted() string {
	e.t.Helper()
	id, _ := e.mustCreate("yk", newsAirlab, strings.TrimSuffix(fullHaber, "}")+`,`+e.asksYear(e.notify.year.SeasonID)+`}`)
	e.mustAction("yk", id, "submit", "")
	return id
}

// asksMail is the draft's e-mail request, to the Teams of paths (none: every
// member).
func (e *newsEnv) asksMail(extra string, paths ...string) string {
	// A merge patch: each names the other away.
	audience := `"all":true,"teamIds":null`
	if len(paths) > 0 {
		ids := make([]string, len(paths))
		for i, p := range paths {
			ids[i] = `"` + e.ids[p] + `"`
		}
		audience = `"all":false,"teamIds":[` + strings.Join(ids, ",") + `]`
	}
	return `"email":{"requested":true,"commercialContentAbsent":true,"audience":{` + audience + `}` + extra + `}`
}

// submitted is a Leader's News that asks to be e-mailed to AIRLAB, waiting
// for YK.
func (e *newsEnv) submitted(extra string) string {
	e.t.Helper()
	id, _ := e.mustCreate("leader", newsAirlab, strings.TrimSuffix(fullHaber, "}")+`,`+e.asksMail(extra, newsAirlab)+`}`)
	e.mustAction("leader", id, "submit", "")
	return id
}

// approved is YK's approval, the e-mail too if the version asks for one.
func (e *newsEnv) approved(id string) {
	e.t.Helper()
	extra := ""
	pending, _ := e.doc(id)["pending"].(map[string]any)
	if asked, _ := pending["email"].(map[string]any); asked["requested"] == true {
		extra = `,"email":{"approved":true}`
	}
	if r := e.approve("yk", id, extra); r.status != 200 {
		e.t.Fatalf("approve: %d %s", r.status, r.body)
	}
}

// draftAsks opens a draft of a News, or edits it, with body.
func (e *newsEnv) draftAsks(as, id, body string) newsResponse {
	e.t.Helper()
	return e.patch(as, id, e.send("yk", fiber.MethodGet, "/v1/news/"+id, "").etag, `{`+body+`}`)
}

func (e *newsEnv) mails(id string) []map[string]any {
	e.t.Helper()
	list, _ := e.doc(id)["emailSends"].([]any)
	out := make([]map[string]any, len(list))
	for i, m := range list {
		out[i] = m.(map[string]any)
	}
	return out
}

func (e *newsEnv) mailRows(id string) (n int) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_mail_outbox WHERE news_id = $1`, id).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *newsEnv) wantMails(name, id string, states ...string) {
	e.t.Helper()
	var got []string
	for _, m := range e.mails(id) {
		got = append(got, m["state"].(string))
	}
	if !slices.Equal(got, states) {
		e.t.Fatalf("%s: e-mails %v, want %v", name, got, states)
	}
}

// Who may ask for which audience: a Leader their own Teams and those below,
// YK any Team and every member, a member none.
func TestNewsEmailAudienceRule(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	for _, c := range []struct {
		name, as, body string
		status         int
		code           string
	}{
		{"another Team's", "leader", e.asksMail("", newsWeblab), 422, news.CodeEmailAudienceNotAllowed},
		{"one of theirs and one that is not", "leader", e.asksMail("", newsAirlab, newsWeblab), 422, news.CodeEmailAudienceNotAllowed},
		{"an area, which is no Team", "leader", e.asksMail("", "/UYELER/ARGE"), 422, news.CodeTeamInvalid},
		{"a protected Team below", "leader", e.asksMail("", newsAirlab+"/SECURE"), 422, news.CodeEmailAudienceNotAllowed},
		{"every member", "leader", e.asksMail(""), 422, news.CodeEmailAudienceNotAllowed},
		{"nobody", "leader", `"email":{"requested":true,"audience":{},"commercialContentAbsent":true}`, 422, news.CodeFieldInvalid},
		{"the Leaders' own Group", "leader", e.asksMail("", newsAirlab+"/LIDERLER"), 422, news.CodeTeamInvalid},
		{"their Team", "leader", e.asksMail("", newsAirlab), 200, ""},
		{"the Team below", "leader", e.asksMail("", newsAirlab, newsCV), 200, ""},
		{"YK: another Team", "yk", e.asksMail("", newsWeblab), 200, ""},
		{"YK: every member", "yk", e.asksMail(""), 200, ""},
		{"the Leader's edit keeps YK's audience", "leader", `"title":"Yeni başlık"`, 200, ""},
		{"YK: the Leaders' own Group", "yk", e.asksMail("", newsAirlab+"/LIDERLER"), 422, news.CodeTeamInvalid},
	} {
		wantStatus(t, c.name, e.draftAsks(c.as, id, c.body).rawResponse, c.status, c.code)
	}
	// Submitted, the audience is the submitter's to choose.
	wantStatus(t, "the Leader submits YK's audience", e.actionIfMatch("leader", id, "submit", "").rawResponse, 422, news.CodeEmailAudienceNotAllowed)
	wantStatus(t, "YK submits it", e.actionIfMatch("yk", id, "submit", "").rawResponse, 200, "")

	silent, _ := e.mustCreate("leader", newsAirlab, strings.TrimSuffix(fullHaber, "}")+`,"email":{"requested":true,"audience":{"teamIds":["`+e.ids[newsAirlab]+`"]}}}`)
	wantStatus(t, "without the statement", e.actionIfMatch("leader", silent, "submit", "").rawResponse, 422, news.CodeIncomplete)
}

var (
	newsYear     = commpref.AudienceYear{SeasonID: uuid.MustParse("20260000-0000-4000-8000-000000000001"), Label: "2026–2027"}
	newsNextYear = commpref.AudienceYear{SeasonID: uuid.MustParse("20270000-0000-4000-8000-000000000001"), Label: "2027–2028"}
)

// The year's members are YK's to choose, by the year they were counted in,
// and only while that is today's.
func TestNewsEmailYearMembersRule(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.notify.year = newsYear
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	year := `"seasonId":"` + newsYear.SeasonID.String() + `"`
	asks := func(audience string) string {
		return `"email":{"requested":true,"commercialContentAbsent":true,"audience":{` + audience + `}}`
	}
	for _, c := range []struct {
		name, as, body string
		status         int
		code           string
	}{
		{"a Leader", "leader", e.asksYear(newsYear.SeasonID), 422, news.CodeEmailAudienceNotAllowed},
		{"no year named", "yk", asks(`"yearMembers":true`), 422, news.CodeFieldInvalid},
		{"everyone too", "yk", asks(`"yearMembers":true,"all":true,` + year), 422, news.CodeFieldInvalid},
		{"a Team too", "yk", asks(`"yearMembers":true,"teamIds":["` + e.ids[newsAirlab] + `"],` + year), 422, news.CodeFieldInvalid},
		{"everyone of a year", "yk", asks(`"all":true,` + year), 422, news.CodeFieldInvalid},
		{"another year's", "yk", e.asksYear(newsNextYear.SeasonID), 409, news.CodeEmailYearChanged},
		{"today's", "yk", e.asksYear(newsYear.SeasonID), 200, ""},
		{"the Leader's edit keeps it", "leader", `"title":"Yeni başlık"`, 200, ""},
	} {
		wantStatus(t, c.name, e.draftAsks(c.as, id, c.body).rawResponse, c.status, c.code)
	}
	wantStatus(t, "the Leader submits it", e.actionIfMatch("leader", id, "submit", "").rawResponse, 422, news.CodeEmailAudienceNotAllowed)
	// The year ends while the draft waits: it is chosen again, not carried on.
	for name, c := range map[string]struct {
		change func()
		status int
		code   string
	}{
		"the next year": {func() { e.notify.year = newsNextYear }, 409, news.CodeEmailYearChanged},
		"no year":       {func() { e.notify.year = commpref.AudienceYear{} }, 409, news.CodeEmailYearUnavailable},
		"switched off":  {func() { e.notify.yearErr = commpref.ErrYearMembersOff }, 409, news.CodeEmailYearUnavailable},
		"unread":        {func() { e.notify.yearErr = errors.New("postgres is down") }, 503, ""},
	} {
		e.notify.set(c.change)
		wantStatus(t, name+": submitted", e.actionIfMatch("yk", id, "submit", "").rawResponse, c.status, c.code)
		e.notify.set(func() { e.notify.year, e.notify.yearErr = newsYear, nil })
	}
	wantStatus(t, "YK submits it", e.actionIfMatch("yk", id, "submit", "").rawResponse, 200, "")
}

// The capabilities name the year to whoever may choose its members, and never
// fail for it.
func TestNewsEmailYearMembersAreOffered(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	offered := func(as string, groups ...string) *commpref.AudienceYear {
		t.Helper()
		caps, err := e.service(nil).CapabilitiesFor(context.Background(), authz.Principal{ID: e.people[as].String(), Groups: groups})
		if err != nil {
			t.Fatal(err)
		}
		return caps.Email.YearMembers
	}
	if y := offered("yk", "/UYELER/YK"); y != nil {
		t.Fatalf("no year: %+v", y)
	}
	e.notify.year = newsYear
	if y := offered("yk", "/UYELER/YK"); y == nil || *y != newsYear {
		t.Fatalf("YK: %+v", y)
	}
	if y := offered("leader", newsAirlab+"/LIDERLER"); y != nil {
		t.Fatalf("a Leader: %+v", y)
	}
	for _, err := range []error{commpref.ErrYearMembersOff, errors.New("postgres is down")} {
		e.notify.yearErr = err
		if y := offered("yk", "/UYELER/YK"); y != nil {
			t.Fatalf("%v: %+v", err, y)
		}
	}
}

// Asked about without a year, the count is of today's and names it; the
// request then carries the year that was counted.
func TestNewsEmailYearMembersCount(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.notify.year = newsYear
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	count := func(as, query string) newsResponse {
		return e.send(as, fiber.MethodGet, "/v1/news/"+id+"/email/count"+query, "")
	}
	r := count("yk", "?yearMembers=true")
	wantStatus(t, "YK", r.rawResponse, 200, "")
	got := newsDoc(t, r)
	audience, year := got["audience"].(map[string]any), got["year"].(map[string]any)
	if audience["yearMembers"] != true || audience["seasonId"] != newsYear.SeasonID.String() || audience["all"] != false ||
		year["seasonId"] != newsYear.SeasonID.String() || year["label"] != newsYear.Label ||
		got["counts"].(map[string]any)["total"] != 5.0 || got["skipped"].(map[string]any)["noAccount"] != 3.0 {
		t.Fatalf("count %v", got)
	}
	last := e.notify.counted[len(e.notify.counted)-1]
	if last.Type != commpref.AudienceYearMembers || last.SeasonID != newsYear.SeasonID || last.Teams != nil || !last.WithoutAccount {
		t.Fatalf("asked %+v", last)
	}
	if all := newsDoc(t, count("yk", "?all=true")); all["year"] != nil || all["audience"].(map[string]any)["seasonId"] != nil {
		t.Fatalf("everyone's count names a year: %v", all)
	}
	wantStatus(t, "of that year", count("yk", "?yearMembers=true&seasonId="+newsYear.SeasonID.String()).rawResponse, 200, "")
	wantStatus(t, "of another", count("yk", "?yearMembers=true&seasonId="+newsNextYear.SeasonID.String()).rawResponse, 409, news.CodeEmailYearChanged)
	wantStatus(t, "a Leader", count("leader", "?yearMembers=true").rawResponse, 422, news.CodeEmailAudienceNotAllowed)
	wantStatus(t, "everyone too", count("yk", "?yearMembers=true&all=true").rawResponse, 422, news.CodeFieldInvalid)
	wantStatus(t, "a year alone", count("yk", "?seasonId="+newsYear.SeasonID.String()).rawResponse, 422, news.CodeFieldInvalid)
	wantStatus(t, "no id", count("yk", "?yearMembers=true&seasonId=2026").rawResponse, 400, "invalid_query")
	wantStatus(t, "no boolean", count("yk", "?yearMembers=yes").rawResponse, 400, "invalid_query")
	e.notify.year = commpref.AudienceYear{}
	wantStatus(t, "no year", count("yk", "?yearMembers=true").rawResponse, 409, news.CodeEmailYearUnavailable)
}

// The year goes with the e-mail to SkyNotify, as an audience of its own: the
// same News may go to everyone too. The approval is refused once the year is
// over, but for the e-mail taken off.
func TestNewsEmailYearMembersGo(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	e.notify.year = newsYear
	id := e.yearSubmitted()
	e.approved(id)
	e.publish(0)
	if r := e.mailPass(0); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	for _, s := range e.notify.sends {
		if s.Audience.Type != "year_members" || s.Audience.Teams != nil || s.Audience.SeasonID == nil || *s.Audience.SeasonID != newsYear.SeasonID {
			t.Fatalf("sent %+v", s.Audience)
		}
	}
	wantStatus(t, "the same members again", e.draftAsks("yk", id, `"title":"Yine","changeNote":"yazım",`+e.asksYear(newsYear.SeasonID)).rawResponse, 409, news.CodeEmailAlreadySent)
	wantStatus(t, "everyone", e.draftAsks("yk", id, `"title":"Yine","changeNote":"yazım","email":{"requested":true,"commercialContentAbsent":true,
		"audience":{"all":true,"yearMembers":null,"seasonId":null}}`).rawResponse, 200, "")

	late := e.yearSubmitted()
	e.notify.set(func() { e.notify.year = newsNextYear })
	wantStatus(t, "approved in the next year", e.approve("yk", late, `,"email":{"approved":true}`).rawResponse, 409, news.CodeEmailYearChanged)
	wantStatus(t, "without the e-mail", e.approve("yk", late, `,"email":{"approved":false}`).rawResponse, 200, "")
	e.publish(0)
	e.mailPass(0)
	if len(e.notify.sends) != 1 || e.mailRows(late) != 0 {
		t.Fatalf("%d sends, %d rows of the late one", len(e.notify.sends), e.mailRows(late))
	}
}

// What SkyNotify answers of the year's members: an older one does not know
// them and the year may end before the hand-over, which end the e-mail; the
// memberships switched off wait. None is tried as an e-mail to everyone.
func TestNewsEmailYearMembersNeverWiden(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	e.notify.year = newsYear
	for _, c := range []struct {
		name   string
		answer *mail.NewsSendError
		state  string
	}{
		{"an older SkyNotify", refused(400, "validation_failed"), news.MailFailed},
		{"the year ended", refused(409, "news_send.year_changed"), news.MailFailed},
		{"no year", refused(409, "news_send.year_not_set"), news.MailFailed},
		{"switched off", refused(503, "news_send.audience_unavailable"), news.MailPending},
	} {
		id := e.yearSubmitted()
		e.approved(id)
		e.publish(0)
		e.notify.set(func() { e.notify.refuse = c.answer })
		e.mailPass(0)
		if m := e.mails(id)[0]; m["state"] != c.state || m["code"] != c.answer.Code {
			t.Fatalf("%s: %v", c.name, m)
		}
	}
	e.notify.set(func() { e.notify.refuse = nil })
	if r := e.mailPass(time.Hour); r.Sent != 1 {
		t.Fatalf("switched on again: %+v", r)
	}
	for _, s := range e.notify.sends {
		if s.Audience.Type != "year_members" {
			t.Fatalf("sent %+v", s.Audience)
		}
	}
}

// A member asks for an e-mail; the Leader says to whom as they pass it on.
func TestNewsEmailMemberAudienceIsTheLeaders(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	if r := e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`); r.status != 200 {
		t.Fatalf("setting: %d %s", r.status, r.body)
	}
	asked := strings.TrimSuffix(fullHaber, "}") + `,"email":{"requested":true,"audience":{},"commercialContentAbsent":true}}`
	wantStatus(t, "a member's audience", e.create("member", newsAirlab, strings.TrimSuffix(fullHaber, "}")+`,`+e.asksMail("", newsAirlab)+`}`).rawResponse,
		422, news.CodeEmailAudienceNotAllowed)
	id, _ := e.mustCreate("member", newsAirlab, asked)
	e.mustAction("member", id, "submit", "")
	forward := func(audience string) newsResponse {
		return e.action("leader", id, "review/forward", `{"versionId":"`+e.pending(id)+`"`+audience+`}`)
	}
	team := `,"email":{"audience":{"teamIds":["` + e.ids[newsAirlab] + `"]}}`
	wantStatus(t, "passed on to nobody", forward("").rawResponse, 422, news.CodeEmailAudienceRequired)
	wantStatus(t, "to every member", forward(`,"email":{"audience":{"all":true}}`).rawResponse, 422, news.CodeEmailAudienceNotAllowed)
	wantStatus(t, "to their Team", forward(team).rawResponse, 200, "")
	if p := e.doc(id)["pending"].(map[string]any); p["leaderEmail"] == nil {
		t.Fatalf("YK does not see the audience: %v", p)
	}
	e.approved(id)
	e.publish(0)
	if r := e.mailPass(0); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	for _, s := range e.notify.sends {
		if s.Audience.Type != "teams" || !slices.Equal(s.Audience.Teams, []string{newsAirlab}) || s.RequestedBy == nil || *s.RequestedBy != e.people["member"] {
			t.Fatalf("sent %+v", s)
		}
	}

	plain, _ := e.mustCreate("member", newsAirlab, fullHaber)
	e.mustAction("member", plain, "submit", "")
	wantStatus(t, "an audience for no request", e.action("leader", plain, "review/forward", `{"versionId":"`+e.pending(plain)+`"`+team+`}`).rawResponse,
		422, news.CodeEmailNotRequested)
}

// The e-mail is written once, as inscribed takes the version, and goes once;
// the News cannot go to the same audience again.
func TestNewsEmailGoesOnceAfterPublication(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	id := e.submitted(`,"subject":"Atölye","preheader":"Kısa"`)
	e.wantMails("submitted", id)
	e.approved(id)
	e.wantMails("approved", id, news.MailWaiting)

	fake.mu.Lock()
	fake.down = true
	fake.mu.Unlock()
	e.publish(0)
	if n := e.mailRows(id); n != 0 {
		t.Fatalf("%d e-mails written while inscribed is down", n)
	}
	e.mailPass(0)
	if len(e.notify.tries) != 0 {
		t.Fatalf("sent before the publication: %v", e.notify.tries)
	}
	fake.mu.Lock()
	fake.down = false
	fake.mu.Unlock()
	e.publish(10 * time.Minute)
	if n := e.mailRows(id); n != 1 {
		t.Fatalf("%d e-mails written", n)
	}
	e.wantMails("published", id, news.MailPending)
	if r := e.mailPass(10 * time.Minute); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	if r := e.mailPass(20 * time.Minute); r.Sent != 0 {
		t.Fatalf("again: %+v", r)
	}
	if len(e.notify.tries) != 1 || !strings.HasPrefix(e.notify.tries[0], "news:"+id+":v1:") {
		t.Fatalf("tries %v", e.notify.tries)
	}
	slug := e.slugOf(id)
	fake.mu.Lock()
	version := fake.items[slug].version
	fake.mu.Unlock()
	got := e.notify.sends[e.notify.tries[0]]
	requested := e.people["leader"]
	if got.RequestedBy == nil || *got.RequestedBy != requested {
		t.Fatalf("requested by %v", got.RequestedBy)
	}
	got.RequestedBy = nil
	want := mail.NewsSend{Slug: slug, Audience: mail.NewsSendAudience{Type: "teams", Teams: []string{newsAirlab}}, Format: "summary",
		Subject: "Atölye", Preheader: "Kısa", CommercialContentAbsent: true, ExpectedVersion: version, ApprovedIn: "core",
		ApprovedBy: e.people["yk"]}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("sent %+v, want %+v", got, want)
	}

	m := e.mails(id)[0]
	counts, _ := m["counts"].(map[string]any)
	delivery, _ := m["delivery"].(map[string]any)
	if m["state"] != news.MailSent || m["taskId"] != e.notify.ids[e.notify.tries[0]].String() || m["format"] != "summary" || m["sentFormat"] != "full" ||
		counts["total"] != 14.0 || counts["alreadyReceived"] != 2.0 || delivery["status"] != "sending" || delivery["sent"] != 10.0 {
		t.Fatalf("the record's e-mail %v", m)
	}
	if k := e.kinds(id); !slices.Contains(k, news.EventEmailSent) {
		t.Fatalf("events %v", k)
	}

	// Corrected without an e-mail: nothing more goes. Asked again: refused.
	wantStatus(t, "a correction", e.draftAsks("leader", id, `"title":"Düzeltme","changeNote":"yazım"`).rawResponse, 200, "")
	wantStatus(t, "the same audience", e.draftAsks("leader", id, e.asksMail("", newsAirlab)).rawResponse, 409, news.CodeEmailAlreadySent)
	e.mustAction("leader", id, "submit", "")
	e.approved(id)
	e.publish(30 * time.Minute)
	if r := e.mailPass(30 * time.Minute); r.Sent != 0 || e.mailRows(id) != 1 {
		t.Fatalf("a correction was e-mailed: %+v", r)
	}
	// Another audience goes.
	wantStatus(t, "another audience", e.draftAsks("leader", id, `"title":"Yine","changeNote":"yazım",`+e.asksMail("", newsCV)).rawResponse, 200, "")
	e.mustAction("leader", id, "submit", "")
	e.approved(id)
	e.publish(40 * time.Minute)
	if r := e.mailPass(40 * time.Minute); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	e.wantMails("both", id, news.MailSent, news.MailSent)
}

// A request made while the same audience's e-mail was not out yet does not
// pass YK either.
func TestNewsEmailSecondRequestIsRefusedAtApproval(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", id, "submit", "")
	e.approved(id)
	wantStatus(t, "asked", e.draftAsks("leader", id, `"title":"Bir","changeNote":"yazım",`+e.asksMail("", newsAirlab)).rawResponse, 200, "")
	e.mustAction("leader", id, "submit", "")
	// Meanwhile it went to them.
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO news_mail_outbox (id, news_id, version_id, version_number, audience_key, idempotency_key,
		audience, format, slug, inscribed_version, state, created_at, next_attempt_at, done_at, task_id)
		SELECT gen_random_uuid(), $1, gen_random_uuid(), 1, 'teams:' || $2::text, 'k', jsonb_build_object('all', false, 'teamIds', jsonb_build_array($2::text)),
		'full', 's', 1, 'sent', now(), now(), now(), gen_random_uuid()`, id, e.ids[newsAirlab]); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "approved", e.approve("yk", id, `,"email":{"approved":true}`).rawResponse, 409, news.CodeEmailAlreadySent)
	wantStatus(t, "approved without it", e.approve("yk", id, `,"email":{"approved":false}`).rawResponse, 200, "")
}

// YK takes the e-mail off at approval: nothing is sent. An approval that says
// nothing of the e-mail does not pass.
func TestNewsEmailTakenOffAtApproval(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.submitted("")
	wantStatus(t, "nothing said of the e-mail", e.approve("yk", id, "").rawResponse, 422, news.CodeEmailDecisionRequired)
	if r := e.approve("yk", id, `,"email":{"approved":false}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	e.publish(0)
	if r := e.mailPass(0); r.Sent != 0 || e.mailRows(id) != 0 {
		t.Fatalf("e-mailed all the same: %+v", r)
	}
	e.wantMails("none", id)
}

// SkyNotify down: tried again under the same key until it is back, then sent
// once, though an answer was lost.
func TestNewsEmailIsTriedAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.submitted("")
	e.approved(id)
	e.publish(0)
	at := time.Duration(0)
	for _, answer := range []*mail.NewsSendError{refused(503, "news_send.audience_unavailable"), refused(409, "news_send.cancel_finishing"),
		refused(403, "forbidden"), refused(0, "")} {
		e.notify.set(func() { e.notify.refuse = answer })
		if r := e.mailPass(at); r.Retried != 1 {
			t.Fatalf("%d %s: %+v", answer.Status, answer.Code, r)
		}
		if r := e.mailPass(at); r.Retried != 0 {
			t.Fatalf("%d %s: again at once: %+v", answer.Status, answer.Code, r)
		}
		at += time.Hour
	}
	e.notify.set(func() { e.notify.refuse, e.notify.lose = nil, true })
	if r := e.mailPass(at); r.Retried != 1 {
		t.Fatalf("%+v", r)
	}
	wantStatus(t, "withdrawn, though it may have gone", e.action("leader", id, "restrict", `{"withdrawEmail":true}`).rawResponse, 409, news.CodeEmailSending)
	e.notify.set(func() { e.notify.lose = false })
	if r := e.mailPass(at + time.Hour); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	if len(e.notify.sends) != 1 || len(slices.Compact(slices.Clone(e.notify.tries))) != 1 {
		t.Fatalf("keys %v", e.notify.tries)
	}
	e.wantMails("sent", id, news.MailSent)
}

// A refusal, a day without SkyNotify and a Team gone end the e-mail, and YK
// is told; one already sent in SkyNotify is that send.
func TestNewsEmailEnds(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	sent := refused(409, "news_send.already_sent")
	task := uuid.New()
	sent.TaskID = &task
	at := time.Duration(0)
	for _, c := range []struct {
		name   string
		answer *mail.NewsSendError
		after  time.Duration
		state  string
		code   string
	}{
		{"refused", refused(409, "news_send.not_published"), 0, news.MailFailed, "news_send.not_published"},
		{"a refusal without a code", refused(400, ""), 0, news.MailFailed, "refused"},
		{"a day", refused(503, ""), 25 * time.Hour, news.MailFailed, "expired"},
		{"already sent there", sent, 0, news.MailSent, "news_send.already_sent"},
	} {
		e.at(at)
		id := e.submitted("")
		e.approved(id)
		e.publish(at)
		e.notify.set(func() { e.notify.refuse = c.answer })
		e.mailPass(at)
		if at += c.after; c.after > 0 {
			e.mailPass(at)
		}
		m := e.mails(id)[0]
		if m["state"] != c.state || m["code"] != c.code {
			t.Fatalf("%s: %v", c.name, m)
		}
		var told int
		if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_notices WHERE news_id = $1 AND kind = 'mail_failed'
			AND audience = 'approvers' AND decision = $2`, id, c.code).Scan(&told); err != nil {
			t.Fatal(err)
		}
		if failed := c.state == news.MailFailed; (told == 1) != failed || slices.Contains(e.kinds(id), news.EventEmailFailed) != failed {
			t.Fatalf("%s: %d notices, events %v", c.name, told, e.kinds(id))
		}
		if c.state == news.MailSent {
			if m["taskId"] != task.String() {
				t.Fatalf("%s: %v", c.name, m)
			}
			continue
		}
		// Given up, the same audience may be asked for again.
		wantStatus(t, c.name+", asked again", e.draftAsks("leader", id, `"title":"Yine","changeNote":"yazım",`+e.asksMail("", newsAirlab)).rawResponse, 200, "")
		at += time.Hour
	}
}

// Two cores at once send each News once.
func TestNewsEmailTwoCores(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	const n = 6
	for range n {
		e.approved(e.submitted(""))
	}
	e.publish(0)
	cores := []*news.Service{e.service(nil), e.service(nil), e.service(nil)}
	reports := make([]news.MailReport, len(cores))
	var wg sync.WaitGroup
	for i, svc := range cores {
		wg.Go(func() { reports[i], _ = svc.MailPass(context.Background()) })
	}
	wg.Wait()
	total := 0
	for _, r := range reports {
		total += r.Sent
	}
	if total != n || len(e.notify.tries) != n || len(e.notify.sends) != n {
		t.Fatalf("%d sent in %d tries of %d keys: %+v", total, len(e.notify.tries), len(e.notify.sends), reports)
	}
}

// A core with e-mails off leaves the rows to the one that sends, but gives up
// one that waited a day.
func TestNewsEmailIsLeftToTheCoreThatSends(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.submitted("")
	e.approved(id)
	e.mailOff = true
	off := e.service(nil)
	e.mailOff = false
	// The publisher of the core that does not send still writes the row.
	e.pub = off
	e.publish(0)
	e.pub = nil
	if r := e.mailPassOf(off); r != (news.MailReport{}) {
		t.Fatalf("the switched-off core took it: %+v", r)
	}
	e.wantMails("left", id, news.MailPending)
	if r := e.mailPass(0); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	late := e.submitted("")
	e.approved(late)
	e.publish(0)
	e.at(25 * time.Hour)
	if r := e.mailPassOf(off); r.Failed != 1 {
		t.Fatalf("%+v", r)
	}
	e.wantMails("given up", late, news.MailFailed)
}

// The e-mail is taken back while it has not gone; the News off the surfaces
// takes it along.
func TestNewsEmailWithdrawn(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	live := func(publish bool) string {
		id := e.submitted("")
		e.approved(id)
		if publish {
			e.publish(0)
		}
		return id
	}
	for _, published := range []bool{false, true} {
		id := live(published)
		if r := e.action("leader", id, "restrict", `{"withdrawEmail":true}`); r.status != 200 {
			t.Fatalf("published %t: %d %s", published, r.status, r.body)
		}
		if !slices.Contains(e.kinds(id), news.EventEmailCancelled) {
			t.Fatalf("published %t: events %v", published, e.kinds(id))
		}
		wantStatus(t, "taken back twice", e.action("leader", id, "restrict", `{"withdrawEmail":true}`).rawResponse, 409, news.CodeNoChange)
	}
	for _, published := range []bool{false, true} {
		id := live(published)
		e.mustAction("leader", id, "unpublish", "")
		if !slices.Contains(e.kinds(id), news.EventEmailCancelled) {
			t.Fatalf("unpublished, published %t: events %v", published, e.kinds(id))
		}
	}
	e.publish(0)
	if r := e.mailPass(0); r.Sent != 0 || len(e.notify.tries) != 0 {
		t.Fatalf("sent all the same: %+v", r)
	}

	// Narrowed otherwise, it goes; gone, it is not taken back.
	id := live(true)
	e.mustAction("leader", id, "restrict", `{"surfaces":["ana-site"]}`)
	e.publish(0)
	if r := e.mailPass(0); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	wantStatus(t, "taken back too late", e.action("leader", id, "restrict", `{"withdrawEmail":true}`).rawResponse, 409, news.CodeEmailAlreadySent)

	// Taken off while SkyNotify is asked: that it went is still recorded.
	racing := live(true)
	e.notify.set(func() { e.notify.during = func() { e.mustAction("leader", racing, "unpublish", "") } })
	if r := e.mailPass(0); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	e.wantMails("gone meanwhile", racing, news.MailSent)

	// Refused meanwhile, it did not go; its answer lost, it may have, and
	// both the record and its audit row say so. Nobody asks again.
	maybe := func(id string) (shown, audited bool) {
		m := e.mails(id)[0]
		if m["state"] != news.MailCancelled {
			t.Fatalf("%v", m)
		}
		if err := e.pool.QueryRow(context.Background(), `SELECT COALESCE((sync ->> 'maybeSent')::boolean, false) FROM news_events
			WHERE news_id = $1 AND kind = 'email_cancelled'`, id).Scan(&audited); err != nil {
			t.Fatal(err)
		}
		shown, _ = m["maybeSent"].(bool)
		return shown, audited
	}
	turnedDown := live(true)
	e.notify.set(func() {
		e.notify.refuse = refused(409, "news_send.not_published")
		e.notify.during = func() { e.mustAction("leader", turnedDown, "unpublish", "") }
	})
	e.mailPass(0)
	if shown, audited := maybe(turnedDown); shown || !audited {
		t.Fatalf("refused while it was cancelled: shown %t, audited %t", shown, audited)
	}
	lost := live(true)
	e.notify.set(func() { e.notify.refuse, e.notify.lose = nil, true })
	if r := e.mailPass(0); r.Retried != 1 {
		t.Fatalf("%+v", r)
	}
	e.mustAction("leader", lost, "unpublish", "")
	if shown, audited := maybe(lost); !shown || !audited {
		t.Fatalf("the answer lost: shown %t, audited %t", shown, audited)
	}
	untried := live(true)
	e.mustAction("leader", untried, "unpublish", "")
	if shown, audited := maybe(untried); shown || audited {
		t.Fatalf("never tried: shown %t, audited %t", shown, audited)
	}
	tries := len(e.notify.tries)
	if e.mailPass(2 * time.Hour); len(e.notify.tries) != tries {
		t.Fatalf("asked again: %v", e.notify.tries)
	}
}

// Taking an e-mail back is offered while it can be: whoever may restrict the
// News, once it is published, until the e-mail is handed over.
func TestNewsEmailWithdrawIsOffered(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	step := func(name, id, as string, can, sending, created bool, state string) {
		t.Helper()
		doc := newsDoc(t, e.send(as, fiber.MethodGet, "/v1/news/"+id, ""))
		if got := doc["can"].(map[string]any)["withdrawEmail"]; got != can {
			t.Errorf("%s: can %v", name, got)
		}
		m := doc["emailSends"].([]any)[0].(map[string]any)
		if got, _ := m["sending"].(bool); got != sending || m["state"] != state || (m["createdAt"] != nil) != created {
			t.Errorf("%s: %v", name, m)
		}
	}
	later := e.submitted("")
	if r := e.approve("yk", later, `,"email":{"approved":true},"publishAt":"`+at(newsNow.Add(time.Hour))+`"`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	step("approved for later", later, "leader", false, false, false, news.MailWaiting)

	id := e.submitted("")
	if got := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id, ""))["can"].(map[string]any)["withdrawEmail"]; got != false {
		t.Errorf("not approved: can %v", got)
	}
	e.approved(id)
	step("published, not on the sites", id, "leader", true, false, true, news.MailWaiting)
	e.publish(0)
	step("on the sites", id, "leader", true, false, true, news.MailPending)
	step("a reader", id, "dkOnly", false, false, true, news.MailPending)
	e.notify.set(func() {
		e.notify.lose = true
		e.notify.during = func() { step("being handed over", id, "leader", false, true, true, news.MailPending) }
	})
	e.mailPass(0)
	step("the answer lost", id, "leader", false, true, true, news.MailPending)
	wantStatus(t, "taken back then", e.action("leader", id, "restrict", `{"withdrawEmail":true}`).rawResponse, 409, news.CodeEmailSending)
	e.notify.set(func() { e.notify.lose = false })
	e.mailPass(time.Hour)
	step("gone", id, "leader", false, false, true, news.MailSent)
}

// An audience's Teams are named for whoever reads the News; one Keycloak no
// longer has, or cannot be read, is left out.
func TestNewsEmailAudienceIsNamed(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("yk", "", strings.TrimSuffix(fullHaber, "}")+`,`+e.asksMail("", newsAirlab, newsWeblab)+`}`)
	gone := uuid.New()
	if _, err := e.pool.Exec(context.Background(), `UPDATE news_versions SET email = jsonb_set(email, '{audience,teamIds}',
		email #> '{audience,teamIds}' || to_jsonb($2::text)) WHERE news_id = $1`, id, gone.String()); err != nil {
		t.Fatal(err)
	}
	teams, _ := e.doc(id)["emailTeams"].(map[string]any)
	if len(teams) != 2 {
		t.Fatalf("named %v", teams)
	}
	for _, path := range []string{newsAirlab, newsWeblab} {
		if team, _ := teams[e.ids[path]].(map[string]any); team["path"] != path || team["displayName"].(map[string]any)["tr"] == "" {
			t.Errorf("%s: %v", path, teams)
		}
	}
	wantStatus(t, "whoever may not read it", e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").rawResponse, 404, "")
	e.down.Store(true)
	if r := e.send("yk", fiber.MethodGet, "/v1/news/"+id, ""); r.status != 200 || newsDoc(t, r)["emailTeams"] != nil {
		t.Errorf("Keycloak down: %d %s", r.status, r.body)
	}
}

// A Keycloak that does not answer holds neither the News nor a write of it up:
// they are answered without the names.
func TestNewsEmailTeamsDoNotHoldTheAnswerUp(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("yk", "", strings.TrimSuffix(fullHaber, "}")+`,`+e.asksMail("", newsAirlab, newsWeblab)+`}`)
	etag := e.send("yk", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.hangs.Store(true)
	for name, ask := range map[string]func() newsResponse{
		"read":  func() newsResponse { return e.send("yk", fiber.MethodGet, "/v1/news/"+id, "") },
		"write": func() newsResponse { return e.patch("yk", id, etag, `{"title":"Yeni başlık"}`) },
	} {
		began := time.Now()
		r := ask()
		if took := time.Since(began); r.status != 200 || newsDoc(t, r)["emailTeams"] != nil || took > 15*time.Second {
			t.Errorf("%s: %d after %s: %s", name, r.status, took, r.body)
		}
	}
	if d := e.doc(id)["draft"].(map[string]any); d["title"] != "Yeni başlık" {
		t.Errorf("written %v", d["title"])
	}
}

// A hidden Team the Leader passed a member's News on to is named to whoever
// may read every Team, not to the member who wrote it.
func TestNewsEmailHiddenTeamIsNotNamedToItsAuthor(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	for path, listing := range map[string]string{newsAirlab: "true", newsCV: "false"} {
		g, err := e.dir.GetGroup(context.Background(), e.ids[path])
		if err != nil {
			t.Fatal(err)
		}
		g.Attributes = map[string]string{"public_listing": listing}
		e.dir.PutGroup(g)
	}
	if r := e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`); r.status != 200 {
		t.Fatalf("setting: %d %s", r.status, r.body)
	}
	id, _ := e.mustCreate("member", newsAirlab, strings.TrimSuffix(fullHaber, "}")+`,"email":{"requested":true,"audience":{},"commercialContentAbsent":true}}`)
	e.mustAction("member", id, "submit", "")
	wantStatus(t, "forwarded", e.action("leader", id, "review/forward", `{"versionId":"`+e.pending(id)+`","email":{"audience":{"teamIds":["`+
		e.ids[newsAirlab]+`","`+e.ids[newsCV]+`"]}}}`).rawResponse, 200, "")
	for as, sees := range map[string]bool{"member": false, "leader": true, "yk": true, "dkOnly": true, "admin": true} {
		d := newsDoc(t, e.send(as, fiber.MethodGet, "/v1/news/"+id, ""))
		teams, _ := d["emailTeams"].(map[string]any)
		if _, named := teams[e.ids[newsCV]]; named != sees || teams[e.ids[newsAirlab]] == nil {
			t.Errorf("%s: %v", as, teams)
		}
		audience := d["pending"].(map[string]any)["leaderEmail"].(map[string]any)["audience"].(map[string]any)
		if ids := audience["teamIds"].([]any); !slices.Contains(ids, any(e.ids[newsCV])) {
			t.Errorf("%s: the audience %v", as, ids)
		}
	}
}

// The count and the test: whoever writes, reviews or approves asks; the test
// goes to nobody but them.
func TestNewsEmailCountAndTest(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	count := func(as, query string) newsResponse {
		return e.send(as, fiber.MethodGet, "/v1/news/"+id+"/email/count"+query, "")
	}
	test := func(as, query string) newsResponse {
		return e.send(as, fiber.MethodPost, "/v1/news/"+id+"/email/test"+query, "")
	}
	wantStatus(t, "no audience", count("leader", "").rawResponse, 422, news.CodeEmailAudienceRequired)
	wantStatus(t, "asked about their Team", count("leader", "?teams="+e.ids[newsAirlab]).rawResponse, 200, "")
	wantStatus(t, "asked about another", count("leader", "?teams="+e.ids[newsWeblab]).rawResponse, 422, news.CodeEmailAudienceNotAllowed)
	wantStatus(t, "asked about all", count("leader", "?all=true").rawResponse, 422, news.CodeEmailAudienceNotAllowed)
	wantStatus(t, "YK about all", count("yk", "?all=true").rawResponse, 200, "")
	wantStatus(t, "no Team id", count("yk", "?teams=x").rawResponse, 400, "invalid_query")
	wantStatus(t, "a reader", count("dkOnly", "?all=true").rawResponse, 403, news.CodeNotWritable)
	wantStatus(t, "someone else", count("outsider", "?all=true").rawResponse, 404, "")

	wantStatus(t, "asked", e.draftAsks("leader", id, e.asksMail("", newsAirlab)).rawResponse, 200, "")
	got := newsDoc(t, count("leader", ""))
	if c := got["counts"].(map[string]any); c["total"] != 14.0 || got["format"] != "summary" || got["sentFormat"] != "full" || got["alreadySent"] != false {
		t.Fatalf("count %v", got)
	}
	last := e.notify.counted[len(e.notify.counted)-1]
	if last.Type != commpref.AudienceTeams || !slices.Equal(last.Teams, []string{e.ids[newsAirlab]}) || last.Kind != commpref.Kind("haber") {
		t.Fatalf("asked %+v", last)
	}

	wantStatus(t, "a reader's test", test("dkOnly", "").rawResponse, 403, news.CodeNotWritable)
	wantStatus(t, "no live version", test("leader", "?version=live").rawResponse, 404, "")
	for range 3 {
		r := test("leader", "")
		wantStatus(t, "a test", r.rawResponse, 202, "")
		if d := newsDoc(t, r); d["sentTo"] != "leader@example.test" || d["sentFormat"] != "full" {
			t.Fatalf("test %v", d)
		}
	}
	wantStatus(t, "a fourth", test("leader", "").rawResponse, 429, news.CodeEmailTestLimit)
	wantStatus(t, "YK's own", test("yk", "").rawResponse, 202, "")
	e.notify.set(func() { e.notify.refuse = refused(503, "") })
	wantStatus(t, "SkyNotify down", test("yk", "").rawResponse, 503, news.CodeEmailUnavailable)
	var to []string
	for _, m := range e.notify.tests {
		to = append(to, m.email)
		if !strings.HasPrefix(m.vars["Subject"].(string), "[Deneme] ") || m.vars["FullBody"] != true || m.vars["BodyHtml"] == "" {
			t.Fatalf("test %v", m.vars)
		}
	}
	if fmt.Sprint(to) != "[leader@example.test leader@example.test leader@example.test yk@example.test]" {
		t.Fatalf("tests went to %v", to)
	}
	if len(e.notify.sends) != 0 {
		t.Fatalf("a test sent the News: %v", e.notify.sends)
	}
	if k := e.kinds(id); !slices.Contains(k, news.EventEmailTest) {
		t.Fatalf("events %v", k)
	}
}

// With e-mails off none is asked for; one asked for before is left out at
// approval, with a warning, unless YK insists.
func TestNewsEmailOff(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.submitted("")
	e.mailOff = true
	off := e.service(nil)
	yk := authz.Principal{ID: e.people["yk"].String(), Groups: []string{"/UYELER/YK"}}
	ctx := context.Background()
	nid := uuid.MustParse(id)
	if caps, err := off.CapabilitiesFor(ctx, yk); err != nil || caps.Email.Enabled {
		t.Fatalf("%+v %v", caps.Email, err)
	}
	problem := func(name string, err error) {
		t.Helper()
		if p := new(news.ProblemError); !errors.As(err, &p) || p.Code != news.CodeEmailOff || p.Status != 409 {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := off.EmailCount(ctx, yk, nid, "", nil)
	problem("the count", err)
	_, err = off.EmailTest(ctx, yk, nid, "")
	problem("the test", err)
	_, err = off.Create(ctx, yk, news.CreateInput{Kind: "haber", Content: news.Content{Title: "x", Email: &news.Email{Requested: true,
		Audience: news.EmailAudience{All: true}, CommercialContentAbsent: true}}})
	problem("a request", err)
	version := uuid.MustParse(e.pending(id))
	_, err = off.Approve(ctx, yk, nid, news.ApproveInput{VersionID: version, Email: &news.EmailDecision{Approved: true}})
	problem("YK insists", err)
	v, err := off.Approve(ctx, yk, nid, news.ApproveInput{VersionID: version})
	if err != nil || !slices.ContainsFunc(v.Warnings, func(w news.Warning) bool { return w.Code == news.WarnEmailOff }) {
		t.Fatalf("approved: %+v %v", v.Warnings, err)
	}
	e.publish(0)
	if n := e.mailRows(id); n != 0 {
		t.Fatalf("%d e-mails", n)
	}
}

// An erased account leaves the e-mail not sent yet, which still goes, without
// them.
func TestNewsEmailForgetsAnErasedAccount(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ published, erased bool }{
		"erased after the publication":  {published: true, erased: true},
		"erased before it":              {erased: true},
		"waiting to be erased, then it": {},
	} {
		t.Run(name, func(t *testing.T) { newsEmailForgets(t, c.published, c.erased) })
	}
}

func newsEmailForgets(t *testing.T, published, erased bool) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.submitted("")
	e.approved(id)
	if published {
		e.publish(0)
	}
	users, ctx := user.NewPostgresStore(e.pool), context.Background()
	for _, name := range []string{"leader", "yk"} {
		if _, err := users.RequestDeletion(ctx, e.people[name], nil); err != nil {
			t.Fatal(err)
		}
		if !erased {
			continue
		}
		if err := users.AnonymizeAccount(ctx, e.people[name], time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if !published {
		e.publish(0)
	}
	var named int
	if err := e.pool.QueryRow(ctx, `SELECT num_nonnulls(approved_by, requested_by) FROM news_mail_outbox WHERE news_id = $1`, id).Scan(&named); err != nil || named != 0 {
		t.Fatalf("%d people named, %v", named, err)
	}
	if r := e.mailPass(0); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	if s := e.notify.sends[e.notify.tries[0]]; s.RequestedBy != nil || s.ApprovedBy != user.DeletedSubject {
		t.Fatalf("named %v and %v", s.RequestedBy, s.ApprovedBy)
	}
}

// How the send went is read until it is over.
func TestNewsEmailDelivery(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.submitted("")
	e.approved(id)
	e.publish(0)
	e.mailPass(0)
	if e.notify.asked != 0 {
		t.Fatalf("asked at once")
	}
	e.mailPass(2 * time.Minute)
	e.mailPass(3 * time.Minute)
	if e.notify.asked != 1 {
		t.Fatalf("asked %d times", e.notify.asked)
	}
	e.notify.set(func() { e.notify.status = "sent" })
	e.mailPass(2 * time.Hour)
	if d := e.mails(id)[0]["delivery"].(map[string]any); d["status"] != "sent" || d["waiting"] != 1.0 || d["undelivered"] != nil {
		t.Fatalf("delivery %v", d)
	}
	asked := e.notify.asked
	e.mailPass(30 * time.Hour)
	if e.notify.asked != asked {
		t.Fatalf("asked after it was over")
	}
}

// A send that waits for its time in SkyNotify is asked about hourly, however
// far its time is, and as often as any other once it has come.
func TestNewsEmailScheduledThere(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, c := range []struct {
		name, status, reason, state, code, event string
		// told is whether the approvers hear of it, free whether the audience
		// may be asked for again.
		told, free bool
	}{
		{"goes at its time", "sent", "", news.MailSent, "", "", false, false},
		{"cancelled there", "cancelled", "", news.MailCancelled, "", news.EventEmailCancelled, false, true},
		{"could not go", "fire_failed", "", news.MailFailed, "fire_failed", news.EventEmailFailed, true, true},
		{"could not go, and why", "fire_failed", "membership_year_over", news.MailFailed, "membership_year_over", news.EventEmailFailed, true, true},
		{"could not go, why unknown to core", "fire_failed", "new_reason", news.MailFailed, "fire_failed", news.EventEmailFailed, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newsPublishingEnv(t)
			e.notify.set(func() { e.notify.status = "scheduled" })
			id := e.submitted("")
			e.approved(id)
			e.publish(0)
			e.mailPass(0)
			e.mailPass(2 * time.Minute)
			e.mailPass(50 * time.Minute)
			if e.notify.asked != 1 {
				t.Fatalf("asked %d times in the first hour", e.notify.asked)
			}
			for d := day; d <= 9*day; d += day {
				e.mailPass(d)
			}
			if d := e.mails(id)[0]["delivery"].(map[string]any); e.notify.asked != 10 || d["status"] != "scheduled" || d["since"] != nil {
				t.Fatalf("asked %d times, %v", e.notify.asked, d)
			}
			// Its time has come.
			at := 10 * day
			e.notify.set(func() { e.notify.status = "sending" })
			e.mailPass(at)
			e.notify.set(func() {
				if e.notify.status = c.status; c.reason != "" {
					e.notify.fireError = &c.reason
				}
			})
			e.mailPass(at + 6*time.Minute)
			e.mailPass(at + 12*time.Minute)
			m := e.mails(id)[0]
			if d := m["delivery"].(map[string]any); e.notify.asked != 13 || d["status"] != c.status || m["state"] != c.state || m["maybeSent"] != nil ||
				c.code != "" && m["code"] != c.code || c.code == "" && m["code"] != nil {
				t.Fatalf("asked %d times, %v", e.notify.asked, m)
			}
			var told int
			if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_notices WHERE news_id = $1 AND kind = 'mail_failed'
				AND audience = 'approvers' AND decision = $2`, id, c.code).Scan(&told); err != nil {
				t.Fatal(err)
			}
			if (told == 1) != c.told || c.event != "" && e.countKind(id, c.event) != 1 {
				t.Fatalf("%d notices, events %v", told, e.kinds(id))
			}
			// An hour after it is over it is asked about no more.
			e.mailPass(at + 2*time.Hour)
			asked := e.notify.asked
			e.mailPass(at + day)
			if e.notify.asked != asked {
				t.Fatal("asked after it was over")
			}
			again := e.draftAsks("leader", id, `"title":"Yine","changeNote":"yazım",`+e.asksMail("", newsAirlab)).rawResponse
			if !c.free {
				wantStatus(t, "asked again", again, 409, "news_email_already_sent")
				return
			}
			wantStatus(t, "asked again", again, 200, "")
			e.mustAction("leader", id, "submit", "")
			e.approved(id)
			e.publish(at + day)
			e.mailPass(at + day)
			e.wantMails("sent again", id, news.MailSent, c.state)
		})
	}
}

// A send whose outcome cannot be learnt says so: it neither failed nor frees
// its audience. One whose outcome is known keeps it.
func TestNewsEmailOutcomeUnknown(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	gone := func(e *newsEnv) {
		e.notify.set(func() { e.notify.ids = map[string]uuid.UUID{} })
	}
	for _, c := range []struct {
		name, status string
		// after changes SkyNotify once it was asked the first time.
		after func(e *newsEnv)
		until time.Duration
		code  any
	}{
		{"not known there", "sending", gone, time.Hour, "result_unknown"},
		{"no answer for a week", "sending", func(e *newsEnv) { e.notify.set(func() { e.notify.silent = true }) }, 8 * day, "result_unknown"},
		{"sending for a week", "sending", func(*newsEnv) {}, 8 * day, "result_unknown"},
		{"known, then not", "sent", gone, 30 * time.Minute, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newsPublishingEnv(t)
			e.notify.set(func() { e.notify.status = c.status })
			id := e.submitted("")
			e.approved(id)
			e.publish(0)
			e.mailPass(0)
			e.mailPass(2 * time.Minute)
			if m := e.mails(id)[0]; m["code"] != nil {
				t.Fatalf("at first: %v", m)
			}
			c.after(e)
			e.mailPass(c.until)
			m := e.mails(id)[0]
			if m["state"] != news.MailSent || m["code"] != c.code || m["delivery"].(map[string]any)["status"] != c.status {
				t.Fatalf("%v", m)
			}
			if slices.Contains(e.kinds(id), news.EventEmailFailed) {
				t.Fatalf("events %v", e.kinds(id))
			}
			asked := e.notify.asked
			e.mailPass(c.until + 2*day)
			if e.notify.asked != asked {
				t.Fatal("asked again")
			}
			wantStatus(t, "asked again", e.draftAsks("leader", id, `"title":"Yine","changeNote":"yazım",`+e.asksMail("", newsAirlab)).rawResponse, 409, "news_email_already_sent")
		})
	}
}

// stop is what SkyNotify says of a stopped send; "" one nobody stopped.
func (f *newsNotify) stop(status, stopped string, remaining *int64) {
	f.set(func() {
		f.status, f.stopped, f.remaining = status, nil, remaining
		if stopped != "" {
			f.stopped = &stopped
		}
	})
}

// A send paused in SkyNotify is asked about hourly past the week, by a person
// (sending) or by itself for its failures (failed): nobody is told that it
// failed. Resumed, its week starts then.
func TestNewsEmailPausedThere(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, status := range []string{"sending", "failed"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newsPublishingEnv(t)
			id := e.submitted("")
			e.approved(id)
			e.publish(0)
			e.mailPass(0)
			want := func(at time.Duration, asked int, stopped, remaining, code any) {
				t.Helper()
				e.mailPass(at)
				m := e.mails(id)[0]
				if d := m["delivery"].(map[string]any); e.notify.asked != asked || d["stopped"] != stopped || d["remaining"] != remaining ||
					m["state"] != news.MailSent || m["code"] != code || d["pausedAt"] != nil {
					t.Fatalf("after %v: asked %d times, %v", at, e.notify.asked, m)
				}
			}
			e.notify.stop(status, "paused", new(int64(7)))
			want(2*time.Minute, 1, "paused", 7.0, nil)
			want(50*time.Minute, 1, "paused", 7.0, nil)
			want(20*day, 2, "paused", 7.0, nil)
			e.notify.stop("sending", "", nil)
			want(21*day, 3, nil, nil, nil)
			want(21*day+6*time.Minute, 4, nil, nil, nil)
			want(25*day, 5, nil, nil, nil)
			// Paused again and left there.
			e.notify.stop(status, "paused", new(int64(3)))
			want(26*day, 6, "paused", 3.0, nil)
			want(115*day, 7, "paused", 3.0, nil)
			want(116*day+time.Hour, 8, "paused", 3.0, "result_unknown")
			want(120*day, 8, "paused", 3.0, "result_unknown")
			var told int
			if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_notices WHERE news_id = $1 AND kind = 'mail_failed'`, id).Scan(&told); err != nil {
				t.Fatal(err)
			}
			if told != 0 || e.countKind(id, news.EventEmailFailed) != 0 {
				t.Fatalf("%d notices, events %v", told, e.kinds(id))
			}
		})
	}
}

// How a send was cancelled, as SkyNotify says it: only one that reached nobody
// frees its audience. A word core does not know is none.
func TestNewsEmailStoppedThere(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, status, stopped string
		remaining             *int64
		state                 string
		wantStopped, wantLeft any
		free                  bool
	}{
		{"cancelled partway", "sent", "cancelled_partway", new(int64(4)), news.MailSent, "cancelled_partway", 4.0, false},
		{"cancelled partway, some failed", "failed", "cancelled_partway", new(int64(4)), news.MailSent, "cancelled_partway", 4.0, false},
		{"cancelled partway, nobody left out", "sent", "cancelled_partway", new(int64(0)), news.MailSent, "cancelled_partway", 0.0, false},
		{"cancelled before its time", "cancelled", "cancelled_before_time", nil, news.MailCancelled, "cancelled_before_time", nil, true},
		{"unknown to core", "sending", "stalled", new(int64(4)), news.MailSent, nil, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newsPublishingEnv(t)
			id := e.submitted("")
			e.approved(id)
			e.publish(0)
			e.mailPass(0)
			e.notify.stop(c.status, c.stopped, c.remaining)
			e.mailPass(2 * time.Minute)
			m := e.mails(id)[0]
			if d := m["delivery"].(map[string]any); m["state"] != c.state || d["status"] != c.status || d["stopped"] != c.wantStopped || d["remaining"] != c.wantLeft {
				t.Fatalf("%v", m)
			}
			again := e.draftAsks("leader", id, `"title":"Yine","changeNote":"yazım",`+e.asksMail("", newsAirlab)).rawResponse
			if c.free {
				wantStatus(t, "asked again", again, 200, "")
			} else {
				wantStatus(t, "asked again", again, 409, "news_email_already_sent")
			}
		})
	}
}

// One lasting failure makes a send read failed while most wait for theirs: it
// is asked about until nobody does, so a pause late in it is seen, and so is
// its end. Nobody is told that it failed.
func TestNewsEmailFailedWhileSending(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.submitted("")
	e.approved(id)
	e.publish(0)
	e.mailPass(0)
	stands := func(at time.Duration, status string, waiting int64, stopped string, remaining *int64) {
		t.Helper()
		e.notify.set(func() { e.notify.waiting = waiting })
		e.notify.stop(status, stopped, remaining)
		e.mailPass(at)
		m := e.mails(id)[0]
		d := m["delivery"].(map[string]any)
		wantStopped, wantLeft := any(nil), any(nil)
		if stopped != "" {
			wantStopped, wantLeft = stopped, float64(*remaining)
		}
		if d["status"] != status || d["waiting"] != float64(waiting) || d["stopped"] != wantStopped || d["remaining"] != wantLeft ||
			m["state"] != news.MailSent || m["code"] != nil {
			t.Fatalf("after %v: %v", at, m)
		}
	}
	// 2,000 people at 25 a minute.
	stands(2*time.Minute, "sending", 1950, "", nil)
	stands(8*time.Minute, "failed", 1800, "", nil)
	stands(62*time.Minute, "failed", 450, "", nil)
	stands(71*time.Minute, "failed", 250, "paused", new(int64(250)))
	stands(3*time.Hour, "failed", 250, "paused", new(int64(250)))
	stands(5*time.Hour, "failed", 200, "", nil)
	stands(7*time.Hour, "failed", 0, "", nil)
	asked := e.notify.asked
	e.mailPass(9 * time.Hour)
	if e.notify.asked != asked {
		t.Fatal("asked after it was over")
	}
	var told int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_notices WHERE news_id = $1 AND kind = 'mail_failed'`, id).Scan(&told); err != nil {
		t.Fatal(err)
	}
	if told != 0 || e.countKind(id, news.EventEmailFailed) != 0 {
		t.Fatalf("%d notices, events %v", told, e.kinds(id))
	}
}

// How long a send that reads failed, or was cancelled partway, is asked about.
func TestNewsEmailAskedUntilNobodyWaits(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, c := range []struct {
		name    string
		stopped string
		// waiting at two hours; none: SkyNotify says no counts.
		waiting int64
		none    bool
		// silent: no answer from then on.
		silent bool
		more   bool
		code   any
	}{
		{"failed, some wait", "", 3, false, false, true, "result_unknown"},
		{"failed, some wait, then no answer", "", 3, false, true, true, "result_unknown"},
		{"failed, nobody waits", "", 0, false, false, false, nil},
		{"failed, no counts", "", 3, true, false, false, nil},
		{"cancelled partway, some under way", "cancelled_partway", 1, false, false, true, "result_unknown"},
		{"cancelled partway, none under way", "cancelled_partway", 0, false, false, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newsPublishingEnv(t)
			id := e.submitted("")
			e.approved(id)
			e.publish(0)
			e.mailPass(0)
			e.notify.set(func() { e.notify.waiting, e.notify.none = c.waiting, c.none })
			var left *int64
			if c.stopped != "" {
				left = new(int64(4))
			}
			e.notify.stop("failed", c.stopped, left)
			e.mailPass(2 * time.Hour)
			asked := e.notify.asked
			e.notify.set(func() { e.notify.silent = c.silent })
			if left != nil {
				// One under way was skipped after all.
				e.notify.stop("failed", c.stopped, new(int64(5)))
			}
			e.mailPass(3 * time.Hour)
			if (e.notify.asked > asked) != c.more {
				t.Fatalf("asked %d times, then %d", asked, e.notify.asked)
			}
			m := e.mails(id)[0]
			if d := m["delivery"].(map[string]any); left != nil && d["remaining"] != map[bool]any{true: 5.0, false: 4.0}[c.more] || m["code"] != nil {
				t.Fatalf("%v", m)
			}
			e.mailPass(8 * day)
			if m := e.mails(id)[0]; m["state"] != news.MailSent || m["code"] != c.code {
				t.Fatalf("after a week: %v", m)
			}
			asked = e.notify.asked
			e.mailPass(10 * day)
			if e.notify.asked != asked {
				t.Fatal("asked again")
			}
		})
	}
}
