package retention_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A withdrawal, permanent failure or late delivery leaves the submission
// cutoff unchanged. A repeat apply leaves the remaining messages alone.
func TestEventMessagesAgeDeletesHistoryAndLedger(t *testing.T) {
	t.Setenv("EVENT_MESSAGES", "off")
	pool := migrated(t)
	ev, holder := uuid.New(), uuid.New()
	exec(t, pool, `INSERT INTO events(id,name,location,owner_team) VALUES ($1,'Event','Hall','WEBLAB')`, ev)
	exec(t, pool, `INSERT INTO tickets(id,event_id,ticket_type,guest_email) VALUES ($1,$2,'GUEST','holder@example.org')`, holder, ev)
	now := testNow
	cutoff := now.Add(-365 * day)
	for _, status := range []string{"queued", "sending", "sent", "cancelled", "failed"} {
		for _, created := range []time.Time{cutoff.Add(-time.Microsecond), cutoff, cutoff.Add(time.Hour)} {
			id := uuid.New()
			due := created.Add(time.Minute)
			var started, sent *time.Time
			attempts := 0
			if status == "sending" || status == "sent" {
				started = &due
				attempts = 1
			}
			if status == "sent" {
				sent = &due
			}
			exec(t, pool, `INSERT INTO event_messages(id,event_id,title,body,audience,created_at,due_at,next_attempt_at,status,started_at,sent_at,attempts)
                VALUES ($1,$2,'Title','Body',ARRAY['active'],$3,$4,$4,$5,$6,$7,$8)`,
				id, ev, created, due, status, started, sent, attempts)
			if status == "sent" {
				exec(t, pool, `INSERT INTO event_message_sends(message_id,ticket_id) VALUES ($1,$2)`, id, holder)
			}
		}
	}
	sweep := sweeper(pool, dryRunConfig(), &now, nil)
	run := func(mode retention.Mode, want, changed int64) {
		t.Helper()
		report, err := sweep.Run(t.Context(), retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: "event_messages_age"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("run %s: %v", mode, err)
		}
		r := results(report)["event_messages_age"]
		if r.Matched != want || r.Changed != changed {
			t.Fatalf("%s: matched %d, changed %d", mode, r.Matched, r.Changed)
		}
	}
	run(retention.ModeDryRun, 5, 0)
	if scalar[int](t, pool, `SELECT count(*) FROM event_messages`) != 15 {
		t.Fatal("dry run changed messages")
	}
	run(retention.ModeApply, 5, 5)
	run(retention.ModeApply, 0, 0)
	if !scalar[bool](t, pool, `SELECT count(*)=10 AND min(created_at)=$1 AND count(DISTINCT status)=5
        AND (SELECT count(*) FROM event_message_sends)=2
        AND EXISTS(SELECT 1 FROM tickets WHERE id=$2) FROM event_messages`, cutoff, holder) {
		t.Fatal("retention boundary or delivery cascade")
	}
}
