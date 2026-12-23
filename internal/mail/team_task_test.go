package mail

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// The five variables always go, a due not known as "", and so does
// allowed_channels: an optional type is refused without it.
func TestTeamTaskBody(t *testing.T) {
	var body []byte
	var key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		key = r.Header.Get("Idempotency-Key")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	n := TeamTask{Person: uuid.New(), TeamID: "team-1", TeamName: "Yapay Zekâ", TaskID: uuid.New(), TaskTitle: "Okuma"}
	if err := sky.TeamTask(t.Context(), TeamTaskReturnedType, "k1", n); err != nil || key != "k1" {
		t.Fatalf("send: %v", err)
	}
	want, err := json.Marshal(map[string]any{
		"type":       "team.task.returned",
		"recipients": []any{map[string]any{"sub": n.Person, "allowed_channels": []string{}}},
		"variables":  map[string]any{"TeamName": "Yapay Zekâ", "TeamId": "team-1", "TaskTitle": "Okuma", "TeamTaskId": n.TaskID, "DueAt": ""},
		"source":     map[string]any{"kind": "team_task", "ref": n.TaskID},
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
	for name, change := range map[string]func(*TeamTask){
		"person": func(n *TeamTask) { n.Person = uuid.Nil }, "task": func(n *TeamTask) { n.TaskID = uuid.Nil },
		"team": func(n *TeamTask) { n.TeamID = "" }, "team name": func(n *TeamTask) { n.TeamName = "" }, "title": func(n *TeamTask) { n.TaskTitle = "" },
	} {
		bad := n
		change(&bad)
		var refused *SendError
		if err := sky.TeamTask(t.Context(), TeamTaskReturnedType, "k1", bad); !errors.As(err, &refused) || !refused.Permanent() || body != nil {
			t.Errorf("no %s: %v", name, err)
		}
	}
	var off *SkyNotify
	if err := off.TeamTask(t.Context(), TeamTaskReturnedType, "k1", n); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Fatalf("no SkyNotify: %v", err)
	}
}
