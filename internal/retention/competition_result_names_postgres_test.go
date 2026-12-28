package retention_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A published name goes with the guest's identity, in every version, and
// with a member's Ticket that lost its owner. A name whose person is still
// there, a hidden one, and a result of the last day stay as they are.
func TestCompetitionResultNamesGoWithTheirTickets(t *testing.T) {
	pool := migrated(t)
	ev, comp, stage, member := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(t, pool, `INSERT INTO users(id,email) VALUES ($1,'member@example.org')`, member)
	exec(t, pool, `INSERT INTO events(id,name,location,owner_team) VALUES ($1,'Event','Hall','WEBLAB')`, ev)
	exec(t, pool, `INSERT INTO competitions(id,event_id,name) VALUES ($1,$2,'Hafta 1')`, comp, ev)
	exec(t, pool, `INSERT INTO competition_stages(id,competition_id,position,strategy) VALUES ($1,$2,1,'manual')`, stage, comp)
	entrant := func(ticketType, first string, owner *uuid.UUID) uuid.UUID {
		t.Helper()
		ticketID, id := uuid.New(), uuid.New()
		exec(t, pool, `INSERT INTO tickets(id,event_id,ticket_type,guest_first_name,guest_last_name,guest_email,owner_id)
			VALUES ($1,$2,$3::text,$4::text,'',CASE WHEN $4::text = '' THEN '' ELSE $4::text || '@example.org' END,$5)`, ticketID, ev, ticketType, first, owner)
		exec(t, pool, `INSERT INTO competition_entrants(id,competition_id) VALUES ($1,$2)`, id, comp)
		exec(t, pool, `INSERT INTO competition_entrant_members(entrant_id,competition_id,ticket_id) VALUES ($1,$2,$3)`, id, comp, ticketID)
		return id
	}
	entrants := []uuid.UUID{
		entrant("GUEST", "", nil), entrant("REGISTERED", "", nil),
		entrant("GUEST", "Ada", nil), entrant("REGISTERED", "", &member), entrant("GUEST", "", nil),
	}
	now := testNow
	for version, age := range []time.Duration{3 * day, 2 * day, time.Hour} {
		id := uuid.New()
		exec(t, pool, `INSERT INTO competition_results(id,competition_id,version,stage_id,strategy,published_at,actor_basis,reason,standings_hash)
			VALUES ($1,$2,$3,$4,'manual',$5,'leader','Neden',repeat('a',64))`, id, comp, version+1, stage, now.Add(-age))
		for i, e := range entrants {
			exec(t, pool, `INSERT INTO competition_result_rows(result_id,position,rank,entrant_id,display_name,name_state,score)
				VALUES ($1,$2,$2,$3,CASE WHEN $4 THEN NULL ELSE 'Name' END,CASE WHEN $4 THEN 'hidden' ELSE 'shown' END,1000)`, id, i+1, e, i == 4)
		}
	}
	// The same people as one team, by the same Tickets, in the first version.
	team := uuid.New()
	exec(t, pool, `INSERT INTO competition_entrants(id,competition_id,kind,team_name) VALUES ($1,$2,'team','Kediler')`, team, comp)
	exec(t, pool, `INSERT INTO competition_result_rows(result_id,position,rank,entrant_id,display_name,team_name,score)
		SELECT id,6,6,$2,'Kediler','Kediler',1000 FROM competition_results WHERE competition_id=$1 AND version=1`, comp, team)
	exec(t, pool, `INSERT INTO competition_result_members(result_id,entrant_id,ticket_id,position,display_name,name_state)
		SELECT r.id,$2,m.ticket_id,w.position,w.display_name,w.name_state
		FROM competition_results r JOIN competition_result_rows w ON w.result_id=r.id
		JOIN competition_entrant_members m ON m.entrant_id=w.entrant_id
		WHERE r.competition_id=$1 AND r.version=1`, comp, team)
	sweep := sweeper(pool, dryRunConfig(), &now, nil)
	run := func(mode retention.Mode, matched, changed int64) {
		t.Helper()
		report, err := sweep.Run(t.Context(), retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: "competition_result_names"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("run %s: %+v %v", mode, report, err)
		}
		if r := results(report)["competition_result_names"]; r.Matched != matched || r.Changed != changed {
			t.Fatalf("%s: matched %d, changed %d", mode, r.Matched, r.Changed)
		}
	}
	run(retention.ModeDryRun, 4, 0)
	run(retention.ModeApply, 4, 4)
	run(retention.ModeApply, 0, 0)
	if !scalar[bool](t, pool, `SELECT count(*) = 4 AND bool_and(position <= 2 AND score = 1000 AND rank = position)
		FROM competition_result_rows WHERE name_state = 'erased'`) {
		t.Error("the wrong rows lost their name")
	}
	report, err := sweep.Run(t.Context(), retention.RunOptions{Mode: retention.ModeApply, Trigger: retention.TriggerCLI, Rule: "competition_result_member_names"})
	if err != nil || results(report)["competition_result_member_names"].Changed != 2 {
		t.Fatalf("members: %+v %v", report, err)
	}
	if !scalar[bool](t, pool, `SELECT count(*) = 5 AND bool_and((name_state = 'erased') = (position <= 2)) FROM competition_result_members`) ||
		!scalar[bool](t, pool, `SELECT display_name = 'Kediler' FROM competition_result_rows WHERE position = 6`) {
		t.Error("the wrong members lost their name, or the team did")
	}
	now = now.Add(day)
	run(retention.ModeApply, 2, 2)
}
