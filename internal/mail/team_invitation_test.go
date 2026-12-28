package mail

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// Every variable goes every time, YtuLogin as the text the template reads,
// and the invited person has no name.
func TestSkyNotifyTeamInvitationPostsByKey(t *testing.T) {
	t.Parallel()
	var payload map[string]any
	var path, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key = r.URL.Path, r.Header.Get("Idempotency-Key")
		body, _ := io.ReadAll(r.Body)
		payload = nil
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	sky := &SkyNotify{BaseURL: srv.URL, TeamInvitationTemplateKey: DefaultTeamInvitationTemplateKey, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	for ytu, want := range map[bool]string{false: "no", true: "yes"} {
		if err := sky.TeamInvitation(t.Context(), "core:key", "ada@example.test", TeamInvitation{TeamName: "WEBLAB", ExpiresAt: "06.01.2027",
			InvitationsURL: "https://my.test/davetler", DeclineURL: "https://my.test/davet/reddet#t=k", NoticeURL: "https://site.test/k.pdf", YTULogin: ytu}); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(payload, map[string]any{
			"template_key": "club.team-invitation", "recipient_email": "ada@example.test", "recipient_full_name": "",
			"body_variables": map[string]any{"InviterName": "", "TeamName": "WEBLAB", "ExpiresAt": "06.01.2027",
				"InvitationsUrl": "https://my.test/davetler", "DeclineUrl": "https://my.test/davet/reddet#t=k", "NoticeUrl": "https://site.test/k.pdf",
				"YtuLogin": want},
		}) || path != "/v1/mail_tasks/single" || key != "core:key" {
			t.Fatalf("%s %v", path, payload)
		}
	}
}

func TestSkyNotifyTeamInvitationOffAndRefused(t *testing.T) {
	t.Parallel()
	off := &SkyNotify{BaseURL: "http://skynotify.invalid", TeamInvitationTemplateKey: " ", Tokens: StaticToken("tok")}
	var nilSky *SkyNotify
	if off.TeamInvitationConfigured() || nilSky.TeamInvitationConfigured() {
		t.Fatal("an empty key or no SkyNotify is on")
	}
	if err := off.TeamInvitation(t.Context(), "core:key", "ada@example.test", TeamInvitation{}); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Fatalf("err %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"code":"mail_task.idempotency_key_reused"}`)
	}))
	t.Cleanup(srv.Close)
	var logs bytes.Buffer
	sky := &SkyNotify{BaseURL: srv.URL, TeamInvitationTemplateKey: "club.team-invitation", Tokens: StaticToken("tok"), HTTP: srv.Client(), Logger: log.New(&logs, "", 0)}
	err := sky.TeamInvitation(t.Context(), "core:key", "ada@example.test", TeamInvitation{DeclineURL: "https://my.test/davet/reddet#t=secret"})
	var refused *SendError
	if !errors.As(err, &refused) || !refused.Permanent() || !refused.KeyReused() {
		t.Fatalf("err %v", err)
	}
	if line := logs.String(); !strings.Contains(line, `"kind":"team_invitation"`) || strings.Contains(line, "ada@") || strings.Contains(line, "secret") {
		t.Fatalf("log %q", line)
	}
}
