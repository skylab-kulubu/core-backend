package mail

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

// One request goes to everybody with their allowed channels, the Team and
// every variable of the type in their own JSON kinds; a request that names
// too much or too little is refused before it goes.
func TestTeamWorkBody(t *testing.T) {
	var body []byte
	var key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		key = r.Header.Get("Idempotency-Key")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	ends := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	n := TeamWork{
		People: []TeamWorkRecipient{{Person: uuid.New(), Channels: []string{"email"}}, {Person: uuid.New()}},
		TeamID: "team-1", TeamName: "Yapay Zekâ", Source: NotificationSource{Kind: "team", Ref: "team-1"}, ExpiresAt: &ends,
		Variables: map[string]any{"MeetingCount": 0, "Online": false, "AttendanceRate": "", "Alerts": []map[string]string{}},
	}
	if err := sky.TeamWork(t.Context(), TeamWeeklyDigestType, "k1", n); err != nil || key != "k1" {
		t.Fatalf("send: %v", err)
	}
	want, err := json.Marshal(map[string]any{
		"type": "team.leader.weekly-digest",
		"recipients": []any{map[string]any{"sub": n.People[0].Person, "allowed_channels": []string{"email"}},
			map[string]any{"sub": n.People[1].Person, "allowed_channels": []string{}}},
		"variables":  map[string]any{"TeamName": "Yapay Zekâ", "TeamId": "team-1", "MeetingCount": 0, "Online": false, "AttendanceRate": "", "Alerts": []any{}},
		"source":     map[string]any{"kind": "team", "ref": "team-1"},
		"expires_at": ends,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got, expected any
	if json.Unmarshal(body, &got) != nil || json.Unmarshal(want, &expected) != nil {
		t.Fatalf("body %s", body)
	}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(expected)
	if string(g) != string(w) {
		t.Fatalf("body\n%s\nwant\n%s", g, w)
	}

	body = nil
	for name, change := range map[string]func(*TeamWork){
		"nobody": func(n *TeamWork) { n.People = nil }, "too many": func(n *TeamWork) { n.People = make([]TeamWorkRecipient, MaxNotificationRecipients+1) },
		"no team": func(n *TeamWork) { n.TeamID = "" }, "no name": func(n *TeamWork) { n.TeamName = "" }, "no source": func(n *TeamWork) { n.Source = NotificationSource{} },
	} {
		bad := n
		change(&bad)
		var refused *SendError
		if err := sky.TeamWork(t.Context(), TeamWeeklyDigestType, "k1", bad); !errors.As(err, &refused) || !refused.Permanent() || body != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := (&SkyNotify{}).TeamWork(t.Context(), TeamWeeklyDigestType, "k1", n); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Errorf("unconfigured: %v", err)
	}
}

// A due notice ends with the due; the task's other notices have no end.
func TestTeamTaskEnds(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	n := TeamTask{Person: uuid.New(), TeamID: "team-1", TeamName: "Yapay Zekâ", TaskID: uuid.New(), TaskTitle: "Okuma"}
	due := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	for _, tc := range []struct {
		ends *time.Time
		want any
	}{{nil, nil}, {&due, due.Format(time.RFC3339)}} {
		n.ExpiresAt = tc.ends
		if err := sky.TeamTask(t.Context(), TeamTaskDueSoonType, "k1", n); err != nil {
			t.Fatal(err)
		}
		if body["expires_at"] != tc.want {
			t.Fatalf("expires_at %v, want %v", body["expires_at"], tc.want)
		}
	}
}
