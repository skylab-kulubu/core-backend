package httpx_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
)

// The phone's switches beyond the Events are on the screen, taken by its PUT
// and by the recipient question only while they are turned on; off, both
// routes answer as they did before.
func TestPhonePreferences(t *testing.T) {
	const path = "/v1/users/me/communication-preferences"
	categories := []string{"account:membership", "account:security", "team:g-weblab:calisma"}
	item := func(category string) string {
		return fmt.Sprintf(`{"items":[{"category":%q,"channel":"push","enabled":false}]}`, category)
	}
	e := newPrefEnv(t, true)
	put := func(body string) rawAnswer { return e.send(t, jsonRequest(e.token(t), path, body)) }
	get := func() rawAnswer {
		req := httptest.NewRequest(fiber.MethodGet, path, nil)
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+e.token(t))
		return e.send(t, req)
	}
	first := get()
	for _, category := range categories {
		if got := put(item(category)); got.status != fiber.StatusBadRequest || !strings.Contains(got.body, `"communication_preference_invalid"`) {
			t.Errorf("off, %s: %d %s", category, got.status, got.body)
		}
	}
	keys := func(body string) string {
		var screen struct {
			Account map[string]map[string]commpref.Cell
			Teams   []struct {
				Kinds map[string]map[string]commpref.Cell
			}
		}
		if err := json.Unmarshal([]byte(body), &screen); err != nil || len(screen.Teams) != 1 {
			t.Fatalf("screen %v %s", err, body)
		}
		var out []string
		for kind, cells := range screen.Account {
			for ch, cell := range cells {
				out = append(out, fmt.Sprint(kind, " ", ch, " ", cell.Effective))
			}
		}
		for ch, cell := range screen.Teams[0].Kinds["calisma"] {
			out = append(out, fmt.Sprint("calisma ", ch, " ", cell.Effective))
		}
		slices.Sort(out)
		return strings.Join(out, ", ")
	}
	if got := keys(first.body); got != "calisma email true" || strings.Contains(first.body, `"account"`) {
		t.Errorf("off: %s in %s", got, first.body)
	}

	e.svc.SetPhone(true)
	if got := keys(get().body); got != "calisma email true, calisma push true, membership push true, security push true" {
		t.Errorf("on: %s", got)
	}
	var last rawAnswer
	for _, category := range categories {
		if last = put(item(category)); last.status != fiber.StatusOK {
			t.Errorf("on, %s: %d %s", category, last.status, last.body)
		}
	}
	if got := keys(last.body); got != "calisma email true, calisma push false, membership push false, security push false" {
		t.Errorf("turned off: %s", got)
	}
	if got := put(`{"items":[{"category":"account:security","channel":"email","enabled":false}]}`); got.status != fiber.StatusBadRequest {
		t.Errorf("security on email: %d %s", got.status, got.body)
	}
	// The rows that are there change nothing once it is off again.
	e.svc.SetPhone(false)
	if again := get(); again.body != first.body {
		t.Errorf("off again:\n%s\n%s", again.body, first.body)
	}
}

func TestRecipientsResolvePhonePush(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	ask := func(category string) answerOf {
		got := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
			fmt.Sprintf(`{"channel":"push","category":%q,"recipients":[{"sub":%q}]}`, category, env.person))
		return answerOf{got.status, string(got.raw)}
	}
	categories := []string{"account:membership", "account:security", "team:g-weblab:calisma"}
	for _, category := range categories {
		if got := ask(category); got.status != fiber.StatusBadRequest || !strings.Contains(got.raw, "recipients_resolve_invalid") {
			t.Errorf("off, %s: %d %s", category, got.status, got.raw)
		}
	}
	env.prefs.SetPhone(true)
	want := fmt.Sprintf(`{"results":[{"matched":true,"sub":%q,"member":true,"yearMember":false,"allowed":true,"reason":null}]}`, env.person)
	for _, category := range categories {
		if got := ask(category); got.status != fiber.StatusOK || got.raw != want {
			t.Errorf("on, %s: %d %s", category, got.status, got.raw)
		}
	}
}

type answerOf struct {
	status int
	raw    string
}
