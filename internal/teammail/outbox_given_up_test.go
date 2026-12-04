package teammail

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// givenUp reads the shared counter's growth since the test began. The
// tests that use it are not parallel: the counter is the process's.
func givenUp(t *testing.T, name string) func(reason outbox.Reason) int64 {
	t.Helper()
	start := map[outbox.Reason]int64{
		outbox.Expired: outbox.GivenUp(name, outbox.Expired),
		outbox.Refused: outbox.GivenUp(name, outbox.Refused),
	}
	return func(reason outbox.Reason) int64 { return outbox.GivenUp(name, reason) - start[reason] }
}

// A body SkyNotify refuses and a change dropped for age are given up on the
// shared outbox counter (docs/outbox-metrics.md); a person who gets no mail
// is not.
func TestServiceCountsGiveUpsOnTheOutboxCounter(t *testing.T) {
	grew := givenUp(t, outbox.TeamMembershipMails)
	f := newFixture(t)

	f.change(t, "/UYELER/ARGE/WEBLAB", true, "")
	f.mail.err = &mail.SendError{Status: http.StatusBadRequest}
	if report, err := f.svc.Pass(context.Background()); err != nil || report.Rejected != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	if grew(outbox.Refused) != 1 || grew(outbox.Expired) != 0 {
		t.Fatalf("refused %d expired %d", grew(outbox.Refused), grew(outbox.Expired))
	}

	f.change(t, "/UYELER/ARGE/WEBLAB", false, "")
	f.mail.err = &mail.SendError{Status: http.StatusServiceUnavailable}
	if _, err := f.svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.clock.now = f.clock.now.Add(GiveUpAfter + time.Second)
	if report, err := f.svc.Pass(context.Background()); err != nil || report.Expired != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	if grew(outbox.Expired) != 1 || grew(outbox.Refused) != 1 {
		t.Fatalf("refused %d expired %d", grew(outbox.Refused), grew(outbox.Expired))
	}

	// Nobody to write to: a designed ending, no give-up.
	f.people.skip[f.ada] = SkipNoEmail
	f.change(t, "/UYELER/ARGE/WEBLAB", true, "")
	if report, err := f.svc.Pass(context.Background()); err != nil || report.Skipped != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	if grew(outbox.Expired) != 1 || grew(outbox.Refused) != 1 {
		t.Fatalf("refused %d expired %d", grew(outbox.Refused), grew(outbox.Expired))
	}
}

func TestNoticesCountGiveUpsOnTheOutboxCounter(t *testing.T) {
	grew := givenUp(t, outbox.PrivilegeNoticeMails)
	f := newNoticeFixture(t)
	f.mail.err = &mail.SendError{Status: http.StatusUnprocessableEntity}
	f.svc.GroupRolesChanged(context.Background(), identity.GroupRolesChange{
		Group: identity.Group{Path: "/UYELER/YK"}, Added: []identity.ClientRole{{ClientID: "core", Role: "audit:read"}}, ActorID: f.act.String(),
	})
	report := f.pass(t)
	if report.Notices.Rejected != 2 || grew(outbox.Refused) != 2 {
		t.Fatalf("report %+v, refused %d", report.Notices, grew(outbox.Refused))
	}

	f.mail.err = &mail.SendError{Status: http.StatusServiceUnavailable}
	f.svc.GroupRolesChanged(context.Background(), identity.GroupRolesChange{
		Group: identity.Group{Path: "/UYELER/YK"}, Removed: []identity.ClientRole{{ClientID: "core", Role: "audit:read"}}, ActorID: f.act.String(),
	})
	f.pass(t)
	f.clock.now = f.clock.now.Add(GiveUpAfter + time.Second)
	report = f.pass(t)
	if report.Notices.Expired != 2 || grew(outbox.Expired) != 2 || grew(outbox.Refused) != 2 {
		t.Fatalf("report %+v, expired %d refused %d", report.Notices, grew(outbox.Expired), grew(outbox.Refused))
	}
}
