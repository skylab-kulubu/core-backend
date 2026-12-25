package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// The name and address of a cancelled record without an account go 90 days
// after it was cancelled, once the rule's own switch says apply. A record that
// stands keeps them however old its year is, in a full apply run too, and the
// payment always stays.
func TestClubMembershipRuleForgetsOnlyCancelledRecords(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	member := uuid.New()
	exec(t, pool, `INSERT INTO users (id, email, first_name, last_name) VALUES ($1, 'uye@example.test', 'Üye', 'Kişi')`, member)
	year := func(last string) uuid.UUID {
		id := uuid.New()
		exec(t, pool, `INSERT INTO seasons (id, name, membership_starts_on, membership_ends_on, membership_fee_kurus)
			VALUES ($1, $2::text, $2::text::date - 300, $2::text::date, 2000)`, id, last)
		return id
	}
	longOver, over, lasting := year("2016-05-31"), year("2025-05-31"), year("2027-04-08")
	record := func(season uuid.UUID, cancelled *time.Time, linked bool) uuid.UUID {
		id := uuid.New()
		var owner *uuid.UUID
		name, address, source := "Ada Lovelace", id.String()+"@example.test", ""
		if linked {
			owner, name, address, source = &member, "", "", "write"
		}
		exec(t, pool, `INSERT INTO club_memberships (id, season_id, user_id, person_name, person_email, amount_kurus, method, received_on, linked_at, link_source, cancelled_at)
			VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), 2000, 'cash', '2025-05-01', CASE WHEN $6 <> '' THEN now() END, NULLIF($6, ''), $7)`,
			id, season, owner, name, address, source, cancelled)
		return id
	}
	ago := func(d time.Duration) *time.Time { at := testNow.Add(-d); return &at }
	mine := record(over, nil, true)
	due := record(lasting, ago(90*day+time.Hour), false)
	stays := []uuid.UUID{record(longOver, nil, false), record(over, nil, false), record(lasting, nil, false), record(over, ago(89*day), false)}
	exec(t, pool, `UPDATE club_memberships SET duplicate_of = $2 WHERE id = $1`, stays[1], mine)
	stillThere := func(id uuid.UUID) bool {
		t.Helper()
		return scalar[bool](t, pool, `SELECT person_name = 'Ada Lovelace' AND person_email IS NOT NULL AND person_expired_at IS NULL FROM club_memberships WHERE id = $1`, id)
	}

	now := testNow
	run := func(config retention.Config, rule string, want counts) {
		t.Helper()
		report, err := sweeper(pool, config, &now, nil).Run(ctx, retention.RunOptions{Mode: retention.ModeApply, Trigger: retention.TriggerCLI, Rule: rule, AllowLarge: true})
		if err != nil {
			t.Fatal(err)
		}
		check(t, rule, report, map[string]counts{rule: want})
	}
	counting := retention.Config{Mode: retention.ModeApply, Period: 90 * day, MediaRecoveryWindow: 30 * day, NewsApply: true}
	const rule = "club_membership_cancelled_people"
	run(counting, rule, counts{1, 0, 0, 0, 0, retention.RuleDryRun})
	if !stillThere(due) {
		t.Fatal("a rule that only counts emptied the record")
	}

	applying := counting
	applying.ClubMembershipApply = true
	run(applying, rule, counts{1, 1, 0, 0, 0, retention.RuleOK})
	run(applying, rule, counts{0, 0, 0, 0, 0, retention.RuleOK})
	if _, err := sweeper(pool, applying, &now, nil).Run(ctx, retention.RunOptions{Mode: retention.ModeApply, Trigger: retention.TriggerCLI, AllowLarge: true}); err != nil {
		t.Fatal(err)
	}
	if !scalar[bool](t, pool, `SELECT num_nonnulls(person_name, person_email, user_id, duplicate_of) = 0 AND person_expired_at IS NOT NULL
		AND amount_kurus = 2000 AND received_on = '2025-05-01' AND method = 'cash' AND erased_at IS NULL FROM club_memberships WHERE id = $1`, due) {
		t.Error("the cancelled record holds the person, or lost the payment")
	}
	for _, id := range stays {
		if !stillThere(id) {
			t.Errorf("%s was emptied", id)
		}
	}
	if scalar[uuid.UUID](t, pool, `SELECT user_id FROM club_memberships WHERE id = $1`, mine) != member {
		t.Error("the record on an account changed")
	}
}
