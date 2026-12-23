package httpx_test

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// A YK member previews a CTFd scoreboard, imports it, takes it back and
// downloads the leaderboard. Each call and refusal is checked against the
// document.
func TestOpenAPISampleCompetitionImports(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk, nobody := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post = fiber.MethodGet, fiber.MethodPost
	sendJSON(t, app, yk, post, "/v1/events/"+eventID+"/applications/guest", `{"firstName":"=Ada","lastName":"Lovelace","email":"ada@example.com"}`)
	id := competitionsSampleField(t, competitionsSampleStatus(t, post, "/events/{eventId}/competitions",
		competitionsSampleCall(t, app, yk, post, "/v1/events/"+eventID+"/competitions", `{"name":"CTF 2026"}`), fiber.StatusCreated), "id")
	comp := "/v1/competitions/" + id
	ticket := competitionsSampleField(t, competitionsSampleStatus(t, get, "/competitions/{id}/entrant-candidates",
		competitionsSampleCall(t, app, yk, get, comp+"/entrant-candidates", ""), fiber.StatusOK), "ticketId")
	competitionsSampleStatus(t, post, "/competitions/{id}/entrants",
		competitionsSampleCall(t, app, yk, post, comp+"/entrants", `{"ticketIds":["`+ticket+`"]}`), fiber.StatusCreated)

	const importsPath, previewPath, revertPath = "/competitions/{id}/imports", "/competitions/{id}/imports/preview", "/competitions/{id}/imports/{importId}/revert"
	says := func(got []byte, wants ...string) string {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(string(got), want) {
				t.Errorf("%s does not say %s", got, want)
			}
		}
		if strings.Contains(string(got), "@example.com") && !strings.Contains(string(got), "***@example.com") {
			t.Errorf("an address is repeated: %s", got)
		}
		return string(got)
	}
	upload := func(token, path string, file []byte, status int, fields map[string]string) []byte {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for name, value := range fields {
			if err := form.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
		if file != nil {
			part, err := form.CreateFormFile("file", "sonuc.csv")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(file); err != nil {
				t.Fatal(err)
			}
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(post, strings.Replace("/v1"+path, "{id}", id, 1), &body)
		req.Header.Set(fiber.HeaderContentType, form.FormDataContentType())
		req.Header.Set("Idempotency-Key", "bir")
		if token != "" {
			req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
		}
		resp, err := app.Test(req, slowRequest)
		if err != nil {
			t.Fatal(err)
		}
		return competitionsSampleStatus(t, post, path, resp, status)
	}
	file := []byte("place,user name,user id,user email,score\r\n1,ada,1,ada@example.com,120.5\r\n2,kim,2,kimse@example.com,10\r\n")
	ctfd := map[string]string{"format": "ctfd"}

	upload("", previewPath, file, fiber.StatusUnauthorized, ctfd)
	upload(nobody, previewPath, file, fiber.StatusForbidden, ctfd)
	says(upload(yk, previewPath, nil, fiber.StatusBadRequest, ctfd), "file_required")
	says(upload(yk, previewPath, file, fiber.StatusBadRequest, map[string]string{"format": "ctfd", "stageId": "1"}), "invalid_id", "stageId")
	says(upload(yk, previewPath, file, fiber.StatusBadRequest, map[string]string{"format": "ctfd", "stageId": uuid.NewString()}), "unknown_stage")
	says(upload(yk, previewPath, file, fiber.StatusBadRequest, nil), `"reason":"import_format_unknown"`)
	says(upload(yk, previewPath, []byte("a,b\n1,2\n"), fiber.StatusBadRequest, ctfd), `"reason":"import_result_columns_missing"`)
	says(upload(yk, previewPath, []byte("place,user name,user email,score,score\n1,a,b,3,4\n"), fiber.StatusBadRequest, ctfd), `"reason":"import_columns_ambiguous"`)
	says(upload(yk, previewPath, []byte("\xff\xfep\x00l\x00"), fiber.StatusBadRequest, ctfd), "import_unreadable")
	says(upload(yk, previewPath, []byte("place,user name,user email,score\n1,a,b,3"+strings.Repeat(",", competition.MaxImportColumns)+"\n"), fiber.StatusRequestEntityTooLarge, ctfd),
		"import_too_many_columns", `"maxColumns":100`)
	says(upload(yk, previewPath, []byte("place,user name,user email,score\n"), fiber.StatusBadRequest, ctfd), "import_empty")
	says(upload(yk, previewPath, bytes.Repeat([]byte("a"), competition.MaxImportFileBytes+1), fiber.StatusRequestEntityTooLarge, ctfd), "import_too_large", `"maxBytes":5242880`)

	preview := upload(yk, previewPath, file, fiber.StatusOK, ctfd)
	says(preview, `"written":1`, `"points":120.5`, `"externalRank":1`, `"code":"entrant_not_found"`, `"skipped":[]`)
	in := map[string]string{"format": "ctfd", "basedOn": competitionsSampleField(t, preview, "basedOn")}
	says(upload(yk, importsPath, file, fiber.StatusBadRequest, in), "import_refused", `"refused":[{"code":"entrant_not_found"`)
	says(upload(yk, importsPath, file, fiber.StatusConflict, map[string]string{"format": "ctfd", "basedOn": "x", "skipRefused": "true"}), "import_changed")
	says(upload(yk, importsPath, file, fiber.StatusBadRequest, map[string]string{"format": "ctfd", "skipRefused": "true"}), "missing_field")
	in["skipRefused"] = "true"
	made := upload(yk, importsPath, file, fiber.StatusCreated, in)
	importID := competitionsSampleField(t, made, "id")
	says(upload(yk, importsPath, file, fiber.StatusCreated, in), importID)
	says(upload(yk, importsPath, file[:len(file)-1], fiber.StatusConflict, in), "idempotency_conflict")
	says(upload(yk, previewPath, file, fiber.StatusOK, ctfd), `"code":"file_imported"`, `"already_recorded"`)

	call := func(token, method, path, target, body string, status int) []byte {
		t.Helper()
		return competitionsSampleStatus(t, method, path, competitionsSampleCall(t, app, token, method, target, body), status)
	}
	says(call(yk, get, "/competitions/{id}/entries", comp+"/entries", "", fiber.StatusOK), `"source":"import:`+importID+`"`, `"importId":"`+importID+`"`, `"externalRank":1`)
	says(call(yk, get, importsPath, comp+"/imports", "", fiber.StatusOK), importID, `"live":1`)
	call(nobody, get, importsPath, comp+"/imports", "", fiber.StatusForbidden)

	const csvPath = "/competitions/{id}/leaderboard.csv"
	board := call(yk, get, csvPath, comp+"/leaderboard.csv", "", fiber.StatusOK)
	if want := "\ufeff\"Derece\";\"Yarışmacı\";\"Tür\";\"Puan\";\"Ceza ve ek puan\"\r\n\"1\";\"'=Ada Lovelace\";\"Bireysel\";\"120,5\";\"\"\r\n"; string(board) != want {
		t.Errorf("leaderboard %q, want %q", board, want)
	}
	if got := string(call(yk, get, csvPath, comp+"/leaderboard.csv?withEmail=true", "", fiber.StatusOK)); !strings.Contains(got, `"E-posta"`) || !strings.Contains(got, `"ada@example.com"`) {
		t.Errorf("leaderboard with addresses %q", got)
	}
	call(yk, get, csvPath, comp+"/leaderboard.csv?withEmail=evet", "", fiber.StatusBadRequest)
	call(nobody, get, csvPath, comp+"/leaderboard.csv", "", fiber.StatusForbidden)
	says(call(yk, get, "/competitions/{id}/history", comp+"/history", "", fiber.StatusOK), "emails_exported", "results_imported")

	revert := comp + "/imports/" + importID + "/revert"
	says(call(yk, post, revertPath, revert, `{}`, fiber.StatusBadRequest), "reason_required")
	call(nobody, post, revertPath, revert, `{"reason":"x"}`, fiber.StatusForbidden)
	says(call(yk, post, revertPath, comp+"/imports/"+uuid.NewString()+"/revert", `{"reason":"x"}`, fiber.StatusNotFound), "import_not_found")
	says(call(yk, post, revertPath, revert, `{"reason":"Yanlış dosya"}`, fiber.StatusOK), `"live":0`, `"revertReason":"Yanlış dosya"`)
	says(call(yk, post, revertPath, revert, `{"reason":"x"}`, fiber.StatusConflict), "import_reverted")
	call(yk, post, "/competitions/{id}/cancel", comp+"/cancel", `{"reason":"x"}`, fiber.StatusOK)
	says(upload(yk, previewPath, file, fiber.StatusConflict, ctfd), "competition_status")
}
