package mail

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestClubMembershipRenewal(t *testing.T) {
	t.Parallel()
	person := uuid.New()
	var body, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, key = r.URL.Path+" "+string(raw), r.Header.Get("Idempotency-Key")
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	s := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	vars := map[string]any{"YearLabel": "2027–2028"}
	for name, c := range map[string]struct {
		to   NotificationRecipient
		want string
	}{
		"an account": {
			NotificationRecipient{Sub: person, UnsubscribeURL: "https://api.example.test/u/a", AccountAddresses: []string{"ada@example.test"}, TurnedOnAt: time.Date(2027, 9, 1, 9, 0, 0, 0, time.UTC)},
			`{"sub":"` + person.String() + `","allowed_channels":["email"],"unsubscribe_url":"https://api.example.test/u/a","account_addresses":["ada@example.test"],"turned_on_at":"2027-09-01T09:00:00Z"}`,
		},
		"an address": {
			NotificationRecipient{Email: "ada@example.test", Name: "Ada Kaya"},
			`{"email":"ada@example.test","name":"Ada Kaya","allowed_channels":["email"]}`,
		},
	} {
		if err := s.ClubMembershipRenewal(t.Context(), "k-1", c.to, vars); err != nil {
			t.Fatal(err)
		}
		if want := `/v1/notifications {"type":"club.membership-renewal","recipients":[` + c.want + `],"variables":{"YearLabel":"2027–2028"}}`; body != want || key != "k-1" {
			t.Errorf("%s: posted %s under %q, want %s", name, body, key, want)
		}
	}
	var refused *SendError
	for name, to := range map[string]NotificationRecipient{"nobody": {}, "both": {Sub: person, Email: "ada@example.test"}} {
		if err := s.ClubMembershipRenewal(t.Context(), "k", to, vars); !errors.As(err, &refused) || !refused.Permanent() {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := (&SkyNotify{}).ClubMembershipRenewal(t.Context(), "k", NotificationRecipient{Sub: person}, vars); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Errorf("no SkyNotify: %v", err)
	}
}
