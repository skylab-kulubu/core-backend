package httpx_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/news"
)

// asksBoth submits a News of WEBLAB for surfaces that asks to be e-mailed to
// WEBLAB, and returns it with the version waiting for YK.
func (e *newsEnv) asksBoth(surfaces string) (id, version string) {
	e.t.Helper()
	return e.asks("webLeader", surfaces+`,`+e.asksMail("", newsWeblab))
}

// countKind is how many audit rows of kind a News has.
func (e *newsEnv) countKind(id, kind string) (n int) {
	e.t.Helper()
	for _, k := range e.kinds(id) {
		if k == kind {
			n++
		}
	}
	return n
}

// One approval answers both: the e-mail YK keeps goes, and the site that did
// not accept is left out. A refusal for either leaves the other as it was.
func TestNewsEmailApprovedWithoutTheSite(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	e.withSites()
	id, version := e.asksBoth(`["ana-site","artlab"]`)

	wantStatus(t, "no answer to the e-mail", e.approve("yk", id, "").rawResponse, 422, news.CodeEmailDecisionRequired)
	if state, _ := e.requestState(version, "artlab"); state != news.RequestWaiting || e.countKind(id, news.EventSurfaceDropped) != 0 {
		t.Fatalf("the refused approval answered the site: %s, %v", state, e.kinds(id))
	}
	r := e.approve("yk", id, `,"email":{"approved":true}`)
	wantStatus(t, "both answered", r.rawResponse, 200, "")
	var codes []string
	for _, w := range newsDoc(t, r)["warnings"].([]any) {
		codes = append(codes, w.(map[string]any)["code"].(string))
	}
	if !slices.Equal(codes, []string{news.WarnSurfacesDropped}) {
		t.Errorf("warnings %v", codes)
	}
	var decision, surfaces string
	if err := e.pool.QueryRow(context.Background(), `SELECT email_decision, array_to_string(surfaces, ',') FROM news_events
		WHERE news_id = $1 AND kind = $2`, id, news.EventApproved).Scan(&decision, &surfaces); err != nil {
		t.Fatal(err)
	}
	if decision != news.EmailDecisionApproved || surfaces != "ana-site" || e.countKind(id, news.EventSurfaceDropped) != 1 {
		t.Errorf("the approval's row: e-mail %s, on %s; %v", decision, surfaces, e.kinds(id))
	}
	e.publish(0)
	if r := e.mailPass(0); r.Sent != 1 {
		t.Fatalf("%+v", r)
	}
	e.wantMails("approved", id, news.MailSent)
	if got := fmt.Sprint(fake.record(e.slugOf(id)).data["surfaces"]); got != "[ana-site]" {
		t.Errorf("the News it reads is on %s", got)
	}

	// Nowhere to go: nothing is approved, the e-mail neither.
	only, _ := e.asksBoth(`["artlab"]`)
	wantStatus(t, "no site left", e.approve("yk", only, `,"email":{"approved":true}`).rawResponse, 409, news.CodeSurfaceNotAccepted)
	e.wantMails("not approved", only)
}

// A site that takes the News off does not touch its e-mail while the News is
// somewhere else: it goes once, of the News as it is then. With the only site
// gone the News is off, and so is an e-mail that has not gone.
func TestNewsEmailWhenASiteTakesTheNewsOff(t *testing.T) {
	t.Parallel()
	const both, only = `["ana-site","artlab"]`, `["artlab"]`
	later := newsNow.Add(24 * time.Hour)
	for _, tt := range []struct {
		name, surfaces string
		// published: inscribed had the version before it was taken off;
		// scheduled: its time had not come.
		published, scheduled bool
		state                string
		mails                []string
	}{
		{"before the publication", both, false, false, news.MailWaiting, []string{news.MailSent}},
		{"after the publication", both, true, false, news.MailPending, []string{news.MailSent}},
		{"before its time", both, false, true, news.MailWaiting, []string{news.MailSent}},
		{"its only site, before the publication", only, false, false, news.MailWaiting, nil},
		{"its only site, after the publication", only, true, false, news.MailPending, []string{news.MailCancelled}},
		{"its only site, before its time", only, false, true, news.MailWaiting, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e, fake, _ := newsPublishingEnv(t)
			e.withSites()
			id, version := e.asksBoth(tt.surfaces)
			wantStatus(t, "accepts", e.answer("artLeader", id, "artlab", "accept", version).rawResponse, 200, "")
			extra := `,"email":{"approved":true}`
			if tt.scheduled {
				extra += `,"publishAt":"` + at(later) + `"`
			}
			wantStatus(t, "approves", e.approve("yk", id, extra).rawResponse, 200, "")
			if tt.published {
				e.publish(0)
			}
			e.wantMails("approved", id, tt.state)
			e.off("artLeader", id, "artlab", "")
			if tt.mails != nil && tt.mails[0] == news.MailSent {
				e.wantMails("taken off", id, tt.state)
			}

			shift := time.Duration(0)
			if tt.scheduled {
				shift = 25 * time.Hour
				e.pass(shift)
			}
			e.publish(shift)
			e.mailPass(shift)
			e.publish(shift + time.Hour)
			e.mailPass(shift + time.Hour)
			e.wantMails("in the end", id, tt.mails...)
			if len(tt.mails) == 0 || tt.mails[0] != news.MailSent {
				if len(e.notify.tries) != 0 {
					t.Fatalf("sent all the same: %v", e.notify.tries)
				}
				if tt.scheduled {
					// The draft still asks, and may be sent on again.
					draft, _ := e.doc(id)["draft"].(map[string]any)
					if asked, _ := draft["email"].(map[string]any); asked["requested"] != true {
						t.Errorf("the draft asks %v", asked)
					}
				}
				if cancelled := e.countKind(id, news.EventEmailCancelled); cancelled != 1 && !tt.scheduled {
					t.Errorf("%d cancelled rows", cancelled)
				}
				return
			}
			if len(e.notify.tries) != 1 {
				t.Fatalf("tries %v", e.notify.tries)
			}
			// SkyNotify mails no older record than the one the row names, and the
			// one there is now is without the site.
			slug := e.slugOf(id)
			record := fake.record(slug)
			sent := e.notify.sends[e.notify.tries[0]]
			if sent.Slug != slug || sent.ExpectedVersion > record.version || fmt.Sprint(record.data["surfaces"]) != "[ana-site]" {
				t.Errorf("sent %+v of version %d on %v", sent, record.version, record.data["surfaces"])
			}
		})
	}
}
