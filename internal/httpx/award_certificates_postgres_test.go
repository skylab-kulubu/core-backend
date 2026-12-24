package httpx_test

import (
	"context"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type awardRender struct{}

func (awardRender) PDF(context.Context, string) ([]byte, error) {
	return []byte("%PDF-1.4 award"), nil
}

// The Award certificate routes answer as the document says, from the
// published result to the public verification.
func TestAwardCertificateRoutes(t *testing.T) {
	ctx := context.Background()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewPostgresStore(pool), ticket.NewPostgresStore(pool), user.NewPostgresStore(pool)
	svc := certificate.NewServiceWithOptions(certificate.NewPostgresStore(pool), tickets, events, users, az, awardRender{}, nil, certificate.Options{PublicAPIOrigin: "https://api.example.test"})
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Certificates = svc
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	member := groupToken(t, keys, memberSub, "/UYELER/ARGE/GAMELAB")

	ev, err := events.Create(ctx, event.Event{Name: "Algoritma Kampı", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusPublished})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := users.Upsert(ctx, user.User{ID: uuid.MustParse(ykSub), Email: "yk@example.com", FirstName: "Yönetim", LastName: "Kurulu"}); err != nil {
		t.Fatal(err)
	}
	guest, competition, stage, entrant, award, result := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Ada', 'Yılmaz', 'ada@example.com')`, []any{guest, ev.ID}},
		{`INSERT INTO competitions (id, event_id, name, status) VALUES ($1, $2, 'AGC Hafta 5', 'closed')`, []any{competition, ev.ID}},
		{`INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 1, 'manual')`, []any{stage, competition}},
		{`INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, []any{entrant, competition}},
		{`INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id) VALUES ($1, $2, $3)`, []any{entrant, competition, guest}},
		{`INSERT INTO competition_awards (id, competition_id, title, kind, position) VALUES ($1, $2, 'Birincilik', 'manual', 1)`, []any{award, competition}},
		{`INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, standings_hash) VALUES ($1, $2, 1, $3, 'manual', 'leader', repeat('a', 64))`, []any{result, competition, stage}},
		{`INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, score, awards)
			VALUES ($1, 1, 1, $2, 'Ada Yılmaz', 1000, jsonb_build_array(jsonb_build_object('id', $3::text, 'title', 'Birincilik')))`, []any{result, entrant, award.String()}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	base := "/v1/competitions/" + competition.String()
	const issuePath, statePath, previewPath = "/competitions/{id}/results/{version}/certificates", "/competitions/{id}/certificates", "/competitions/{id}/awards/{awardId}/certificate-preview"
	call := func(token, method, path, target string, want int, contains string) string {
		t.Helper()
		body := string(certificatesSampleStatus(t, method, path, certificatesSampleCall(t, app, token, method, target, ""), want))
		if !strings.Contains(body, contains) {
			t.Fatalf("%s %s: no %s in %s", method, target, contains, body)
		}
		return body
	}
	call("", fiber.MethodPost, issuePath, base+"/results/1/certificates", fiber.StatusUnauthorized, "")
	call(member, fiber.MethodPost, issuePath, base+"/results/1/certificates", fiber.StatusForbidden, "")
	call(yk, fiber.MethodPost, issuePath, base+"/results/0/certificates", fiber.StatusBadRequest, `"param":"version"`)
	call(yk, fiber.MethodPost, issuePath, base+"/results/2/certificates", fiber.StatusNotFound, "")
	call(yk, fiber.MethodPost, issuePath, base+"/results/1/certificates", fiber.StatusAccepted, `"queued":1`)
	if n, err := svc.ProcessNext(ctx, 5); err != nil || n != 1 {
		t.Fatalf("issue %d %v", n, err)
	}
	state := call(yk, fiber.MethodGet, statePath, base+"/certificates", fiber.StatusOK, `"issuedVersion":1`)
	if !strings.Contains(state, `"status":"valid"`) || strings.Contains(state, "ada@example.com") {
		t.Fatalf("state %s", state)
	}
	call(member, fiber.MethodGet, statePath, base+"/certificates", fiber.StatusForbidden, "")
	call(yk, fiber.MethodGet, statePath, "/v1/competitions/"+uuid.NewString()+"/certificates", fiber.StatusNotFound, "")
	call(yk, fiber.MethodGet, previewPath, base+"/awards/"+award.String()+"/certificate-preview", fiber.StatusOK, "%PDF")
	call(yk, fiber.MethodGet, previewPath, base+"/awards/"+uuid.NewString()+"/certificate-preview", fiber.StatusNotFound, "")

	certs, err := certificate.NewPostgresStore(pool).AwardCertificates(ctx, competition)
	if err != nil || len(certs) != 1 {
		t.Fatalf("certificates %+v %v", certs, err)
	}
	call("", fiber.MethodGet, "/public/certificates/{serial}", "/v1/public/certificates/"+certs[0].Serial, fiber.StatusOK,
		`"kind":"award","award":{"title":"Birincilik","competitionName":"AGC Hafta 5"}`)

	reissue := func(body string, want int, contains string) {
		t.Helper()
		got := string(certificatesSampleStatus(t, fiber.MethodPost, "/certificates/{serial}/reissue",
			certificatesSampleCall(t, app, yk, fiber.MethodPost, "/v1/certificates/"+certs[0].Serial+"/reissue", body), want))
		if !strings.Contains(got, contains) {
			t.Fatalf("reissue %s: no %s in %s", body, contains, got)
		}
	}
	reissue(`{"unlessReplaced":1}`, fiber.StatusBadRequest, `"invalid_body"`)
	reissue(`{"unlessReplaced":true}`, fiber.StatusAccepted, `"reason":"reissue"`)
	reissue(`{"unlessReplaced":true}`, fiber.StatusConflict, "")
	if n, err := svc.ProcessNext(ctx, 5); err != nil || n != 1 {
		t.Fatalf("reissue %d %v", n, err)
	}
	reissue(`{"unlessReplaced":true}`, fiber.StatusConflict, `"certificate_replaced"`)

	if _, err := pool.Exec(ctx, `INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, reason, standings_hash)
		VALUES ($1, $2, 2, $3, 'manual', 'leader', 'Düzeltme', repeat('b', 64))`, uuid.New(), competition, stage); err != nil {
		t.Fatal(err)
	}
	call(yk, fiber.MethodPost, issuePath, base+"/results/1/certificates", fiber.StatusConflict, `"result_outdated"`)
	call(yk, fiber.MethodPost, "/certificates/{serial}/reissue", "/v1/certificates/"+certs[0].Serial+"/reissue", fiber.StatusConflict, `"award_not_granted"`)
}
