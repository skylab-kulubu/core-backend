package certificate_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// awardMail is a SkyNotify that takes Award certificates' mails; err is what
// it answers.
type awardMail struct {
	recMail
	mu   sync.Mutex
	err  error
	sent []string
}

func (m *awardMail) post(line string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err == nil {
		m.sent = append(m.sent, line)
	}
	return m.err
}

func (m *awardMail) take() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.sent
	m.sent = nil
	slices.Sort(out)
	return out
}

func (m *awardMail) CertificateMail(_ context.Context, _, email, _ string, _ map[string]string) error {
	return m.post("participation " + email)
}

func (m *awardMail) AwardCertificateConfigured() bool { return true }

func (m *awardMail) AwardCertificateMail(_ context.Context, _, email, _ string, vars map[string]string, _ []mail.Attachment) error {
	return m.post("address " + email + " " + vars["AwardName"] + " " + vars["CompetitionName"])
}

func (m *awardMail) AwardCertificateNotification(_ context.Context, _ string, to mail.CertificateRecipient, _ uuid.UUID, vars map[string]string, _ []mail.Attachment) error {
	return m.post("inbox " + to.Email + " " + vars["AwardName"] + " " + vars["CompetitionName"])
}

// lockedRender is a renderer several workers use at once.
type lockedRender struct {
	mu   sync.Mutex
	html string
}

func (r *lockedRender) PDF(_ context.Context, html string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.html = html
	return []byte("%PDF-1.4 award"), nil
}

// awardFixture is a Competition with two Awards, an Entrant of its own (Ada)
// and a team of an account (Can) and a Guest (Bob).
type awardFixture struct {
	pgAuto
	mail                         *awardMail
	render                       *lockedRender
	eventID, competition         uuid.UUID
	first, second                uuid.UUID
	ada, can                     uuid.UUID
	adaEntrant, team             uuid.UUID
	adaTicket, canTicket, guestT uuid.UUID
	version                      int
}

func newAwardFixture(t *testing.T) *awardFixture {
	t.Helper()
	ctx := context.Background()
	f := &awardFixture{pgAuto: newPGAuto(t), mail: &awardMail{}, render: &lockedRender{}}
	for _, id := range []*uuid.UUID{&f.competition, &f.first, &f.second, &f.ada, &f.can, &f.adaEntrant, &f.team, &f.adaTicket, &f.canTicket, &f.guestT} {
		*id = uuid.New()
	}
	f.svc = f.core(false)
	f.eventID = f.create(t, autoEvent{name: "Algoritma Kampı", rule: certificate.RuleOnce, status: event.StatusPublished})
	users := user.NewPostgresStore(f.pool)
	for id, name := range map[uuid.UUID]string{f.ada: "Ada", f.can: "Can"} {
		if _, _, err := users.Upsert(ctx, user.User{ID: id, Email: strings.ToLower(name) + "@example.com", FirstName: name, LastName: "Yılmaz"}); err != nil {
			t.Fatal(err)
		}
	}
	stage := uuid.New()
	f.exec(t, `INSERT INTO tickets (id, event_id, ticket_type, owner_id) VALUES ($1, $3, 'REGISTERED', $4), ($2, $3, 'REGISTERED', $5)`, f.adaTicket, f.canTicket, f.eventID, f.ada, f.can)
	f.exec(t, `INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Bob', 'Kaya', 'bob@example.com')`, f.guestT, f.eventID)
	f.exec(t, `INSERT INTO competitions (id, event_id, name, status, entrant_mode) VALUES ($1, $2, 'AGC Hafta 5', 'closed', 'both')`, f.competition, f.eventID)
	f.exec(t, `INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 1, 'manual')`, stage, f.competition)
	f.exec(t, `INSERT INTO competition_entrants (id, competition_id, kind, team_name) VALUES ($1, $3, 'individual', ''), ($2, $3, 'team', 'Takım 42')`, f.adaEntrant, f.team, f.competition)
	f.exec(t, `INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id) VALUES ($1, $3, $4), ($2, $3, $5), ($2, $3, $6)`, f.adaEntrant, f.team, f.competition, f.adaTicket, f.canTicket, f.guestT)
	f.exec(t, `INSERT INTO competition_awards (id, competition_id, title, kind, position) VALUES ($1, $3, 'Birincilik', 'manual', 1), ($2, $3, 'İkincilik', 'manual', 2)`, f.first, f.second, f.competition)
	return f
}

func (f *awardFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f *awardFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// core is one more core copy over the database, its Award mails on or off.
func (f *awardFixture) core(mailOn bool) certificate.Service {
	return certificate.NewServiceWithOptions(certificate.NewPostgresStore(f.pool), ticket.NewPostgresStore(f.pool), f.events, user.NewPostgresStore(f.pool),
		authz.NewAuthorizer(authz.DefaultPolicy()), f.render, f.mail, certificate.Options{PublicAPIOrigin: "https://api.example.test", AwardMail: mailOn})
}

// resultRow is one row of a published version: an Entrant, its place and
// its Awards by title.
type resultRow struct {
	entrant uuid.UUID
	rank    int
	team    string
	awards  map[uuid.UUID]string
}

func (f *awardFixture) publish(t *testing.T, rows ...resultRow) uuid.UUID {
	t.Helper()
	f.version++
	id := uuid.New()
	f.exec(t, `INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, reason, standings_hash)
		SELECT $1, $2, $3, s.id, 'manual', 'leader', CASE WHEN $3 = 1 THEN '' ELSE 'Düzeltme' END, repeat('a', 64)
		FROM competition_stages s WHERE s.competition_id = $2`, id, f.competition, f.version)
	for i, row := range rows {
		awards := []map[string]any{}
		for award, title := range row.awards {
			awards = append(awards, map[string]any{"id": award, "title": title})
		}
		raw, err := json.Marshal(awards)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, team_name, score, awards)
			VALUES ($1, $2, $3, $4, 'Yarışmacı', NULLIF($5, ''), 1000, $6::jsonb)`, id, i+1, row.rank, row.entrant, row.team, string(raw))
		if row.team != "" {
			f.exec(t, `INSERT INTO competition_result_members (result_id, entrant_id, ticket_id, position, display_name)
				SELECT $1, m.entrant_id, m.ticket_id, row_number() OVER (ORDER BY m.ticket_id), 'Üye' FROM competition_entrant_members m WHERE m.entrant_id = $2`, id, row.entrant)
		}
	}
	return id
}

func (f *awardFixture) adaFirst() resultRow {
	return resultRow{f.adaEntrant, 1, "", map[uuid.UUID]string{f.first: "Birincilik"}}
}

func (f *awardFixture) teamSecond() resultRow {
	return resultRow{f.team, 2, "Takım 42", map[uuid.UUID]string{f.second: "İkincilik"}}
}

func (f *awardFixture) issue(t *testing.T) certificate.AwardIssue {
	t.Helper()
	got, err := f.svc.IssueAwards(context.Background(), f.leader, f.competition, f.version)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// work runs every replica's job worker at once until no job is due.
func (f *awardFixture) work(t *testing.T, replicas ...certificate.Service) {
	t.Helper()
	var wg sync.WaitGroup
	for _, svc := range append(replicas, f.svc) {
		wg.Go(func() {
			for {
				n, err := svc.ProcessNext(context.Background(), 2)
				if err != nil {
					t.Error(err)
				}
				if err != nil || n == 0 {
					return
				}
			}
		})
	}
	wg.Wait()
}

// follow runs both replicas' FollowResults at once.
func (f *awardFixture) follow(t *testing.T, replicas ...certificate.Service) {
	t.Helper()
	var wg sync.WaitGroup
	for _, svc := range append(replicas, f.svc) {
		wg.Go(func() {
			if err := svc.FollowResults(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

// active is the Ticket's active Award certificates' serials.
func (f *awardFixture) active(t *testing.T, ticketID uuid.UUID) []string {
	t.Helper()
	state, err := f.svc.AwardCertificates(context.Background(), f.leader, f.competition)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range state.Certificates {
		if c.TicketID == ticketID && c.Status == "valid" {
			out = append(out, c.Serial)
		}
	}
	return out
}

func conflictWith(err error, code string) bool {
	var refused *certificate.ConflictError
	return errors.As(err, &refused) && refused.Code == code && errors.Is(err, certificate.ErrConflict)
}

func TestAwardCertificatesAreIssuedOnce(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	other := f.core(false)
	f.publish(t, f.adaFirst(), f.teamSecond())

	got := f.issue(t)
	if got.Queued != 3 || len(got.Batches) != 2 || got.Batches[0].Reason != "award" || got.Batches[0].TemplateSource != certificate.SourceClubDefault {
		t.Fatalf("issue: %+v", got)
	}
	if again := f.issue(t); again.Queued != 0 || again.Pending != 3 || len(again.Batches) != 0 {
		t.Fatalf("asked again while they wait: %+v", again)
	}
	f.work(t, other)
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE kind = 'award'`); n != 3 {
		t.Fatalf("%d award certificates, want one for each member", n)
	}
	if again := f.issue(t); again.Queued != 0 || again.Unchanged != 3 {
		t.Fatalf("asked again once issued: %+v", again)
	}
	if n := f.count(t, `SELECT count(*) FROM certificate_mails`); n != 3 {
		t.Fatalf("%d mails queued, want 3", n)
	}

	serials := f.active(t, f.canTicket)
	if len(serials) != 1 {
		t.Fatalf("Can's: %v", serials)
	}
	public, err := f.svc.Verify(ctx, serials[0])
	if err != nil || public.Kind != certificate.KindAward || public.Attendance != nil ||
		public.Award == nil || *public.Award != (certificate.PublicAward{Title: "İkincilik", CompetitionName: "AGC Hafta 5", TeamName: "Takım 42"}) {
		t.Fatalf("verify: %+v %v", public, err)
	}
	mine, err := f.svc.Mine(ctx, authz.Principal{ID: f.ada.String()})
	if err != nil || len(mine) != 1 || mine[0].Kind != certificate.KindAward || mine[0].Award.Title != "Birincilik" || mine[0].Share.Title != "Birincilik sertifikası" {
		t.Fatalf("mine: %+v %v", mine, err)
	}

	// The Event's own certificates do not count them.
	if list, err := f.svc.ListByEvent(ctx, f.leader, f.eventID); err != nil || len(list) != 0 {
		t.Fatalf("the Event's certificates: %+v %v", list, err)
	}
	if batches, err := f.svc.ListBatches(ctx, f.leader, f.eventID); err != nil || len(batches) != 0 {
		t.Fatalf("the Event's batches: %+v %v", batches, err)
	}
	if _, err := f.svc.QueueManual(ctx, f.leader, f.eventID, f.adaTicket, "Katıldı"); err != nil {
		t.Fatalf("a participation certificate beside the award's: %v", err)
	}
	f.work(t)
	summary, err := f.svc.Summary(ctx, f.leader, f.eventID)
	if err != nil || summary.IssuedCount != 1 || summary.QueuedCount != 0 {
		t.Fatalf("summary: %+v %v", summary, err)
	}
	if len(f.active(t, f.adaTicket)) != 1 {
		t.Fatal("the participation certificate took the award's place")
	}
}

func TestAwardCertificatesFollowACorrectedResult(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	other := f.core(false)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.work(t)
	ada, can := f.active(t, f.adaTicket)[0], f.active(t, f.canTicket)[0]

	// The team falls to third place: its two certificates change, Ada's
	// stays as it is.
	third := f.teamSecond()
	third.rank = 3
	f.publish(t, f.adaFirst(), third)
	if _, err := f.svc.IssueAwards(ctx, f.leader, f.competition, 1); !conflictWith(err, certificate.CodeResultOutdated) {
		t.Fatalf("the older version: %v", err)
	}
	f.follow(t, other)
	if n := f.count(t, `SELECT count(*) FROM certificate_jobs j JOIN certificate_batches b ON b.id = j.batch_id WHERE j.status = 'queued' AND b.requested_by IS NULL`); n != 2 {
		t.Fatalf("%d jobs after two copies followed, want the team's 2", n)
	}
	if got := f.active(t, f.canTicket); len(got) != 1 || got[0] != can {
		t.Fatalf("the old one goes only with its replacement: %v", got)
	}
	f.work(t, other)
	got := f.active(t, f.canTicket)
	if len(got) != 1 || got[0] == can || f.active(t, f.adaTicket)[0] != ada {
		t.Fatalf("after the correction: %v", got)
	}
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE serial = $1 AND revoked_at IS NOT NULL AND superseded_by_result_id IS NOT NULL`, can); n != 1 {
		t.Error("the replaced certificate is not revoked by the version")
	}
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE award_rank = 3 AND revoked_at IS NULL`); n != 2 {
		t.Errorf("%d certificates with the new place, want 2", n)
	}

	// One a person revoked stays revoked; the team's go with its Award.
	if err := f.svc.Revoke(ctx, f.leader, ada); err != nil {
		t.Fatal(err)
	}
	f.publish(t, f.adaFirst(), resultRow{f.team, 3, "Takım 42", nil})
	f.follow(t, other)
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE revoked_at IS NULL`); n != 0 {
		t.Fatalf("%d certificates stand without an Award", n)
	}
	if again := f.issue(t); again.RevokedByHand != 1 || again.Queued != 0 {
		t.Fatalf("revoked by hand: %+v", again)
	}
	if _, err := f.svc.Reissue(ctx, f.leader, got[0], certificate.ReissueInput{}); !conflictWith(err, certificate.CodeAwardNotGranted) {
		t.Fatalf("reissue without the Award: %v", err)
	}
	batch, err := f.svc.Reissue(ctx, f.leader, ada, certificate.ReissueInput{})
	if err != nil || batch.Reason != "reissue" || batch.AwardID == nil || *batch.AwardID != f.first {
		t.Fatalf("reissue: %+v %v", batch, err)
	}
	if _, err := f.svc.Reissue(ctx, f.leader, ada, certificate.ReissueInput{}); !errors.Is(err, certificate.ErrConflict) {
		t.Fatalf("reissue twice: %v", err)
	}
	f.work(t)
	if got := f.active(t, f.adaTicket); len(got) != 1 || got[0] == ada {
		t.Fatalf("reissued: %v", got)
	}

	// The Award comes back: a certificate a version took is issued again.
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.follow(t, other)
	f.work(t)
	if len(f.active(t, f.canTicket)) != 1 || len(f.active(t, f.guestT)) != 1 {
		t.Fatal("the Award given back issued nothing")
	}
}

// A job claimed before a correction writes nothing after it.
func TestAwardCertificateOfAnOldVersionIsNotWritten(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	store := certificate.NewPostgresStore(f.pool)
	old := f.publish(t, f.adaFirst())
	f.issue(t)
	jobs, err := store.ClaimJobs(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim %+v %v", jobs, err)
	}
	f.publish(t, resultRow{f.adaEntrant, 2, "", map[uuid.UUID]string{f.second: "İkincilik"}})
	if _, current, err := store.AwardGrant(ctx, old, f.first, f.adaTicket); err != nil || current {
		t.Fatalf("the old version's grant: current=%v %v", current, err)
	}
	f.follow(t)
	err = store.IssueAward(ctx, jobs[0], certificate.Certificate{
		ID: uuid.New(), EventID: f.eventID, TicketID: f.adaTicket, OwnerID: &f.ada, Serial: "ESKI", RecipientName: "Ada Yılmaz", TemplateSource: "clubDefault",
		Award: &certificate.CertificateAward{CompetitionID: f.competition, ResultID: old, AwardID: f.first, Title: "Birincilik", Rank: 1, CompetitionName: "AGC Hafta 5"},
	}, nil, true)
	if !errors.Is(err, certificate.ErrLeaseLost) {
		t.Fatalf("the old holder writes: %v", err)
	}
	f.work(t)
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE award_title = 'İkincilik' AND revoked_at IS NULL`); n != 1 || len(f.active(t, f.adaTicket)) != 1 {
		t.Fatal("not only the new version's certificate stands")
	}
	if n := f.count(t, `SELECT count(*) FROM certificate_batches WHERE status = 'cancelled'`); n != 1 {
		t.Error("the old version's batch is not cancelled")
	}
}

// A certificate a person revokes while its replacement waits is not issued
// again by it, only by a reissue.
func TestAwardCertificateRevokedWhileItsReplacementWaits(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst())
	f.issue(t)
	f.work(t)
	ada := f.active(t, f.adaTicket)[0]
	changed := f.adaFirst()
	changed.awards = map[uuid.UUID]string{f.first: "Haftanın birincisi"}
	f.publish(t, changed)
	f.follow(t)
	if err := f.svc.Revoke(ctx, f.leader, ada); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	if got := f.active(t, f.adaTicket); len(got) != 0 {
		t.Fatalf("the replacement brought it back: %v", got)
	}
	if n := f.count(t, `SELECT count(*) FROM certificate_jobs j JOIN certificate_batches b ON b.id = j.batch_id WHERE j.status = 'cancelled' AND b.status = 'cancelled'`); n != 1 {
		t.Fatalf("%d jobs cancelled with their batch, want 1", n)
	}
	if again := f.issue(t); again.RevokedByHand != 1 || again.Queued != 0 {
		t.Fatalf("asked again: %+v", again)
	}
	if _, err := f.svc.Reissue(ctx, f.leader, ada, certificate.ReissueInput{}); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE award_title = 'Haftanın birincisi' AND revoked_at IS NULL`); n != 1 {
		t.Fatalf("%d reissued, want 1", n)
	}

	// Revoked after the job was found to stand, while it prints.
	store := certificate.NewPostgresStore(f.pool)
	result := f.publish(t, f.adaFirst())
	f.follow(t)
	jobs, err := store.ClaimJobs(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim %+v %v", jobs, err)
	}
	if stands, err := store.AwardJobStands(ctx, jobs[0]); err != nil || !stands {
		t.Fatalf("stands %v %v", stands, err)
	}
	if err := f.svc.Revoke(ctx, f.leader, f.active(t, f.adaTicket)[0]); err != nil {
		t.Fatal(err)
	}
	if err := store.IssueAward(ctx, jobs[0], certificate.Certificate{
		ID: uuid.New(), EventID: f.eventID, TicketID: f.adaTicket, OwnerID: &f.ada, Serial: "GEC", RecipientName: "Ada Yılmaz", TemplateSource: "clubDefault",
		Award: &certificate.CertificateAward{CompetitionID: f.competition, ResultID: result, AwardID: f.first, Title: "Birincilik", Rank: 1, CompetitionName: "AGC Hafta 5"},
	}, nil, true); !errors.Is(err, certificate.ErrLeaseLost) {
		t.Fatalf("the job that printed writes: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE revoked_at IS NULL OR serial = 'GEC'`); n != 0 {
		t.Fatalf("%d certificates after the revocation", n)
	}
}

// A cancelled Competition's waiting jobs are cancelled; one cancelled with
// its Event waits for the Event.
func TestAwardCertificateOfACancelledCompetition(t *testing.T) {
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.exec(t, `UPDATE competitions SET status_before_event_cancel = status, cancelled_with_event_at = now(), status = 'cancelled', cancel_reason = 'Etkinlik iptal edildi.' WHERE id = $1`, f.competition)
	f.work(t)
	if n := f.count(t, `SELECT count(*) FROM certificate_jobs WHERE status = 'running'`); n != 3 || f.count(t, `SELECT count(*) FROM certificates`) != 0 {
		t.Fatalf("cancelled with its Event: %d jobs wait, want 3 and no certificate", n)
	}
	f.exec(t, `UPDATE competitions SET status = status_before_event_cancel, status_before_event_cancel = NULL, cancelled_with_event_at = NULL, cancel_reason = '' WHERE id = $1`, f.competition)
	f.exec(t, `UPDATE certificate_jobs SET lease_until = now() - interval '1 minute' WHERE ticket_id = $1`, f.adaTicket)
	f.work(t)
	if len(f.active(t, f.adaTicket)) != 1 {
		t.Fatal("brought back with its Event: not issued")
	}
	f.exec(t, `UPDATE competitions SET status = 'cancelled', cancel_reason = 'Kopya' WHERE id = $1`, f.competition)
	f.exec(t, `UPDATE certificate_jobs SET lease_until = now() - interval '1 minute' WHERE status = 'running'`)
	f.work(t)
	if n := f.count(t, `SELECT count(*) FROM certificate_jobs WHERE status = 'cancelled'`); n != 2 || f.count(t, `SELECT count(*) FROM certificates WHERE revoked_at IS NULL`) != 1 {
		t.Fatalf("cancelled: %d jobs cancelled, want 2 and Ada's certificate alone", n)
	}
}

// The certificates are of who was in the team when the version was
// published: who left since keeps theirs, who joined since gets one with the
// next version, when who left loses theirs. A person's own Entrant has no
// published member.
func TestAwardCertificatesAreThePublishedMembers(t *testing.T) {
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.work(t)
	joined := uuid.New()
	f.exec(t, `INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Cem', 'Ak', 'cem@example.com')`, joined, f.eventID)
	f.exec(t, `DELETE FROM competition_entrant_members WHERE entrant_id = $1 AND ticket_id = $2`, f.team, f.canTicket)
	f.exec(t, `INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id) VALUES ($1, $2, $3)`, f.team, f.competition, joined)
	if again := f.issue(t); again.Unchanged != 3 || again.Queued != 0 || again.Revoked != 0 {
		t.Fatalf("after the team changed: %+v", again)
	}
	if len(f.active(t, f.canTicket)) != 1 || len(f.active(t, joined)) != 0 || len(f.active(t, f.adaTicket)) != 1 {
		t.Fatal("not the published members' certificates")
	}
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.follow(t)
	f.work(t)
	if len(f.active(t, f.canTicket)) != 0 || len(f.active(t, joined)) != 1 || len(f.active(t, f.adaTicket)) != 1 {
		t.Fatal("not the next version's members' certificates")
	}
}

func TestAwardCertificateRefusals(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	issue := func(p authz.Principal, competition uuid.UUID, version int) error {
		_, err := f.svc.IssueAwards(ctx, p, competition, version)
		return err
	}
	if err := issue(f.leader, f.competition, 1); !errors.Is(err, certificate.ErrNotFound) {
		t.Errorf("before a result: %v", err)
	}
	f.publish(t, f.adaFirst(), f.teamSecond())
	member := authz.Principal{ID: f.can.String(), Groups: []string{"/UYELER/ARGE/GAMELAB"}}
	if err := issue(member, f.competition, 1); !errors.Is(err, certificate.ErrForbidden) {
		t.Errorf("a member of another team: %v", err)
	}
	if _, err := f.svc.AwardCertificates(ctx, member, f.competition); !errors.Is(err, certificate.ErrForbidden) {
		t.Errorf("a member of another team reads: %v", err)
	}
	if err := issue(f.leader, uuid.New(), 1); !errors.Is(err, certificate.ErrNotFound) {
		t.Errorf("no such competition: %v", err)
	}
	// Can's Ticket is cancelled, the Guest's address was taken off.
	f.exec(t, `UPDATE tickets SET status = 'cancelled', cancelled_at = now(), cancelled_by = 'operator' WHERE id = $1`, f.canTicket)
	f.exec(t, `UPDATE tickets SET guest_email = '' WHERE id = $1`, f.guestT)
	if got := f.issue(t); got.Queued != 1 || got.WithoutRecipient != 2 {
		t.Errorf("without a recipient: %+v", got)
	}
	f.exec(t, `UPDATE competitions SET status = 'cancelled', cancel_reason = 'Ertelendi' WHERE id = $1`, f.competition)
	if err := issue(f.leader, f.competition, 1); !conflictWith(err, certificate.CodeCompetitionStatus) {
		t.Errorf("a cancelled competition: %v", err)
	}
	f.exec(t, `UPDATE events SET status = 'draft' WHERE id = $1`, f.eventID)
	if err := issue(f.leader, f.competition, 1); !errors.Is(err, event.ErrNotPublished) {
		t.Errorf("a draft event: %v", err)
	}
}

// The nearest bound template that prints the Award serves it.
func TestAwardCertificateTemplateOrder(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst(), f.teamSecond())
	store := certificate.NewPostgresStore(f.pool)
	template := func(name string, award bool) uuid.UUID {
		t.Helper()
		kind := "staticText"
		if award {
			kind = "awardTitle"
		}
		layout := certificate.Layout{Width: 1123, Height: 794, Orientation: "landscape", Elements: []certificate.Element{
			{ID: "title", Kind: kind, Text: "Katılım", Width: 100, Height: 40, FontSize: 20},
			{ID: "name", Kind: "recipientName", Y: 50, Width: 100, Height: 40, FontSize: 20},
			{ID: "serial", Kind: "serial", Y: 100, Width: 100, Height: 40, FontSize: 10},
		}}
		item, err := store.CreateTemplate(ctx, certificate.Template{Name: name, OwnerTeam: "ARTLAB", SourceKind: "sky", DraftLayout: layout})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateVersion(ctx, certificate.TemplateVersion{TemplateID: item.ID, Layout: layout, AssetManifest: map[string]certificate.VersionAssetRef{}, Checksum: name}); err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	bind := func(scope, key string, id uuid.UUID) error {
		_, err := f.svc.SetBinding(ctx, f.leader, certificate.Binding{Scope: scope, ScopeKey: key, TemplateID: id})
		return err
	}
	plain := template("Düz", false)
	want := func(step, source string, id uuid.UUID) {
		t.Helper()
		state, err := f.svc.AwardCertificates(ctx, f.leader, f.competition)
		if err != nil {
			t.Fatal(err)
		}
		if got := state.Awards[0]; got.AwardID != f.first || got.Source != source || got.TemplateID != id {
			t.Errorf("%s: %+v, want %s %s", step, got, source, id)
		}
	}
	want("nothing bound", certificate.SourceClubDefault, certificate.DefaultAwardTemplateID)
	for _, step := range []struct{ scope, key, source string }{
		{certificate.ScopeOwnerTeam, "ARTLAB", certificate.SourceOwnerTeam},
		{certificate.ScopeEvent, f.eventID.String(), certificate.SourceEvent},
	} {
		// One without the Award's title serves participation alone.
		if err := bind(step.scope, step.key, plain); err != nil {
			t.Fatal(err)
		}
		if state, err := f.svc.AwardCertificates(ctx, f.leader, f.competition); err != nil || state.Awards[0].Source == step.source {
			t.Errorf("a %s template without the title: %+v %v", step.scope, state.Awards, err)
		}
		id := template(step.scope, true)
		if err := bind(step.scope, step.key, id); err != nil {
			t.Fatal(err)
		}
		want(step.scope, step.source, id)
	}
	for _, step := range []struct{ scope, key, source string }{
		{certificate.ScopeCompetition, f.competition.String(), certificate.SourceCompetition},
		{certificate.ScopeAward, f.first.String(), certificate.SourceAward},
	} {
		var refused *certificate.InvalidError
		if err := bind(step.scope, step.key, plain); !errors.As(err, &refused) || refused.Code != certificate.CodeTemplateAwardMissing {
			t.Errorf("a %s template without the title: %v", step.scope, err)
		}
		if err := bind(step.scope, uuid.NewString(), plain); !errors.Is(err, certificate.ErrNotFound) {
			t.Errorf("an unknown %s: %v", step.scope, err)
		}
		id := template(step.scope, true)
		if err := bind(step.scope, step.key, id); err != nil {
			t.Fatal(err)
		}
		want(step.scope, step.source, id)
	}
	// The other Award takes the Competition's, participation the Event's.
	state, err := f.svc.AwardCertificates(ctx, f.leader, f.competition)
	if err != nil || state.Awards[1].Source != certificate.SourceCompetition {
		t.Errorf("the other award: %+v %v", state.Awards, err)
	}
	if resolved, err := f.svc.ResolveTemplate(ctx, f.leader, f.eventID); err != nil || resolved.Source != certificate.SourceEvent {
		t.Errorf("participation: %s %v", resolved.Source, err)
	}
	if bindings, err := f.svc.ListBindings(ctx, f.leader); err != nil || len(bindings) != 4 {
		t.Errorf("the leader's bindings: %+v %v", bindings, err)
	}
	if _, err := f.svc.PreviewAward(ctx, f.leader, f.competition, f.first); err != nil || !strings.Contains(f.render.html, "Birincilik") {
		t.Errorf("preview: %v", err)
	}
	if err := f.svc.ClearBinding(ctx, f.leader, certificate.ScopeAward, f.first.String()); err != nil {
		t.Fatal(err)
	}
	if state, err := f.svc.AwardCertificates(ctx, f.leader, f.competition); err != nil || state.Awards[0].Source != certificate.SourceCompetition {
		t.Errorf("cleared: %+v %v", state.Awards, err)
	}
}

// The mails wait, visibly, while the switch is off; a refused one is failed
// and goes again when the certificates are asked for again.
func TestAwardCertificateMails(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.work(t)
	send := func(svc certificate.Service) {
		t.Helper()
		if _, err := svc.ProcessMails(ctx, 10); err != nil {
			t.Fatal(err)
		}
	}
	mails := func(status, code string) int {
		t.Helper()
		return f.count(t, `SELECT count(*) FROM certificate_mails WHERE status = $1 AND error_code = $2`, status, code)
	}
	f.follow(t)
	send(f.svc)
	if got := f.mail.take(); len(got) != 0 || mails("queued", "award_mail_off") != 3 {
		t.Fatalf("switch off: sent %v", got)
	}
	state, err := f.svc.AwardCertificates(ctx, f.leader, f.competition)
	if err != nil || state.MailOn || state.Certificates[0].Mail == nil || state.Certificates[0].Mail.ErrorCode != "award_mail_off" {
		t.Fatalf("what the panel sees: %+v %v", state, err)
	}

	f.svc = f.core(true)
	f.follow(t)
	if mails("queued", "") != 3 {
		t.Fatal("the switch on did not let them go")
	}
	// No template yet: they wait for their next try, saying why.
	f.mail.err = &mail.SendError{Status: http.StatusNotFound}
	send(f.svc)
	if mails("queued", "skynotify_404") != 3 {
		t.Fatal("no template: the mails do not wait")
	}
	f.exec(t, `UPDATE certificate_mails SET next_attempt_at = now()`)
	f.mail.err = &mail.SendError{Status: http.StatusBadRequest}
	send(f.svc)
	if mails("failed", "skynotify_400") != 3 {
		t.Fatal("refused mails are not failed")
	}
	f.mail.err = nil
	if again := f.issue(t); again.MailsQueued != 3 || again.Queued != 0 {
		t.Fatalf("asked again: %+v", again)
	}
	send(f.svc)
	want := []string{"address bob@example.com İkincilik AGC Hafta 5", "inbox ada@example.com Birincilik AGC Hafta 5", "inbox can@example.com İkincilik AGC Hafta 5"}
	if got := f.mail.take(); !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
	if again := f.issue(t); again.MailsQueued != 0 {
		t.Fatalf("sent mails go again: %+v", again)
	}
}

// A certificate whose mail failed and whose holder's result changed at the same
// time brings one mail: its replacement's.
func TestAwardCertificateReplacedWithAFailedMailMailsOnce(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.svc = f.core(true)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.work(t)
	f.mail.err = &mail.SendError{Status: http.StatusBadRequest}
	if _, err := f.svc.ProcessMails(ctx, 10); err != nil {
		t.Fatal(err)
	}
	f.mail.err = nil
	f.mail.take()
	changed := f.adaFirst()
	changed.awards = map[uuid.UUID]string{f.first: "Haftanın birincisi"}
	f.publish(t, changed, f.teamSecond())
	if got := f.issue(t); got.Queued != 1 || got.MailsQueued != 2 {
		t.Fatalf("queued %d, mails again %d; want Ada's replacement and the team's 2 mails", got.Queued, got.MailsQueued)
	}
	for range 2 {
		if _, err := f.svc.ProcessMails(ctx, 10); err != nil {
			t.Fatal(err)
		}
		f.work(t)
	}
	want := []string{"address bob@example.com İkincilik AGC Hafta 5", "inbox ada@example.com Haftanın birincisi AGC Hafta 5", "inbox can@example.com İkincilik AGC Hafta 5"}
	if got := f.mail.take(); !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

// Erasing an account treats its Award certificate as any other, and issues
// it none after.
func TestAwardCertificateOfAnErasedAccount(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.work(t)
	ada := f.active(t, f.adaTicket)[0]
	users := user.NewPostgresStore(f.pool)
	if _, err := users.RequestDeletion(ctx, f.ada, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, f.ada, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM certificates WHERE serial = $1 AND kind = 'award' AND owner_id IS NULL AND recipient_email = '' AND recipient_name = 'Ada Yılmaz'`, ada); n != 1 {
		t.Error("the certificate still names the account")
	}
	if public, err := f.svc.Verify(ctx, ada); err != nil || public.Status != "valid" || public.Award.Title != "Birincilik" {
		t.Errorf("verify: %+v %v", public, err)
	}
	changed := f.adaFirst()
	changed.awards = map[uuid.UUID]string{f.first: "Haftanın birincisi"}
	f.publish(t, changed, f.teamSecond())
	f.follow(t)
	f.work(t)
	if got := f.active(t, f.adaTicket); len(got) != 1 || got[0] != ada {
		t.Errorf("a corrected version reissued it: %v", got)
	}
}
