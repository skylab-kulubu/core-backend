package shorturl

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// refusingStore writes no click.
type refusingStore struct {
	*MemoryStore
	why error
}

func (s *refusingStore) RecordHit(context.Context, uuid.UUID, Hit) (URL, error) { return URL{}, s.why }

// A click that is lost costs the person nothing, and is counted by its
// reason: without the link and without the person.
func TestLostClicksAreCounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := &refusingStore{MemoryStore: NewMemoryStore()}
	svc := NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	link, err := svc.Create(ctx, authz.Principal{ID: owner.String(), Roles: []string{"url:access"}}, "https://example.test/", "kulup")
	if err != nil {
		t.Fatal(err)
	}
	for _, why := range []error{
		fmt.Errorf("timeout: %w", context.DeadlineExceeded),
		&pgconn.PgError{Code: "57014"},
		fmt.Errorf("lock: %w", &pgconn.PgError{Code: "55P03"}),
		errors.New("connection reset"),
		&pgconn.PgError{Code: "53300"},
	} {
		store.why = why
		if to, err := svc.Redirect(ctx, "kulup", Hit{UserID: &owner, IP: "203.0.113.9"}); err != nil || to.ID != link.ID || to.URL != link.URL {
			t.Errorf("%v: the hop %+v %v", why, to, err)
		}
	}
	const want = `# TYPE skylab_short_link_clicks_lost_total counter
skylab_short_link_clicks_lost_total{reason="timed_out"} 3
skylab_short_link_clicks_lost_total{reason="not_written"} 2
`
	if got := svc.Prometheus(); got != want {
		t.Errorf("metrics:\n%s", got)
	}
	if text := svc.Prometheus(); strings.Contains(text, "kulup") || strings.Contains(text, owner.String()) {
		t.Errorf("a link or a person in the metrics: %s", text)
	}
}
