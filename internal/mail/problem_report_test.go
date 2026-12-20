package mail

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestProblemReportedSendsOnlyTheCount(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	var body []byte
	var key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		key = r.Header.Get("Idempotency-Key")
		if r.URL.Path != "/v1/notifications" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	r := ProblemReport{Leaders: []uuid.UUID{a, b}, AppName: "SkyApp", Count: 3, PanelURL: "https://panel.example.test/reports"}
	if err := sky.ProblemReported(t.Context(), "k1", r); err != nil || key != "k1" {
		t.Fatalf("send: %v", err)
	}
	var got struct {
		Type       string                     `json:"type"`
		Recipients []map[string]any           `json:"recipients"`
		Variables  map[string]json.RawMessage `json:"variables"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Type != ProblemReportedType || len(got.Recipients) != 2 {
		t.Fatalf("body %s", body)
	}
	for i, want := range []uuid.UUID{a, b} {
		p := got.Recipients[i]
		channels, _ := p["allowed_channels"].([]any)
		if len(p) != 2 || p["sub"] != want.String() || !slices.Equal(channels, []any{"email", "inbox"}) {
			t.Fatalf("recipient %d: %v", i, p)
		}
	}
	keys := make([]string, 0, len(got.Variables))
	for k := range got.Variables {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"AppName", "Count", "PanelUrl"}) || string(got.Variables["Count"]) != "3" ||
		bytes.Contains(body, []byte(`"source"`)) {
		t.Fatalf("variables %s", body)
	}
}

func TestProblemReportedRefusesAnIncompleteNotice(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	ok := ProblemReport{Leaders: []uuid.UUID{uuid.New()}, AppName: "SkyApp", Count: 1, PanelURL: "https://panel.example.test/x"}
	for name, r := range map[string]ProblemReport{
		"no leaders": {AppName: "SkyApp", Count: 1, PanelURL: ok.PanelURL},
		"nil leader": {Leaders: []uuid.UUID{uuid.Nil}, AppName: "SkyApp", Count: 1, PanelURL: ok.PanelURL},
		"no app":     {Leaders: ok.Leaders, Count: 1, PanelURL: ok.PanelURL},
		"no count":   {Leaders: ok.Leaders, AppName: "SkyApp", PanelURL: ok.PanelURL},
		"no link":    {Leaders: ok.Leaders, AppName: "SkyApp", Count: 1},
	} {
		var refused *SendError
		if err := sky.ProblemReported(t.Context(), "k", r); !errors.As(err, &refused) || !refused.Permanent() {
			t.Errorf("%s: %v", name, err)
		}
	}
	var refused *SendError
	if err := sky.ProblemReported(t.Context(), "", ok); !errors.As(err, &refused) || calls != 0 {
		t.Fatal("sent without a key")
	}
	if err := (&SkyNotify{Tokens: StaticToken("tok"), HTTP: srv.Client()}).ProblemReported(t.Context(), "k", ok); !errors.Is(err, ErrTemplateUnconfigured) || calls != 0 {
		t.Fatal("sent without SkyNotify")
	}
}
