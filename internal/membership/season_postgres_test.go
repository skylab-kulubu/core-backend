package membership_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// A Season with a membership record is not archived, a cancelled record's
// neither, and one being written is waited for. A Season whose membership
// year another one took meanwhile does not come back.
func TestASeasonWithMembershipsIsNotArchived(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, member := c.person("yekta"), c.person("ayse")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)

	// Without a record it goes and comes back, its membership year with it.
	for range 2 {
		if err := c.seasons.Archive(ctx, year, &yk); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := c.seasons.GetIncludingArchived(ctx, year); err != nil || s.ArchivedAt == nil || s.ArchivedBy == nil || *s.ArchivedBy != yk {
		t.Fatalf("archived %+v, %v", s, err)
	}
	if _, ok, err := c.store.CurrentYear(ctx); err != nil || ok {
		t.Fatalf("an archived Season is the year: %v", err)
	}
	if _, _, err := c.store.SetYear(ctx, year, membership.YearSettings{StartsOn: "2026-09-01", EndsOn: "2027-08-31", FeeKurus: 1}, yk); !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("the settings of an archived Season: %v", err)
	}
	other := c.year("Yedek", "2027-08-01", "2028-07-31", yk)
	if err := c.seasons.Restore(ctx, year); !errors.Is(err, season.ErrMembershipOverlap) {
		t.Fatalf("back over another's days: %v", err)
	}
	if err := c.seasons.Archive(ctx, other, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := c.seasons.Restore(ctx, year); err != nil {
			t.Fatal(err)
		}
	}
	if y, ok, err := c.store.CurrentYear(ctx); err != nil || !ok || y.SeasonID != year || y.FeeKurus != 2000 {
		t.Fatalf("restored %+v, %v, %v", y, ok, err)
	}
	if err := c.seasons.Archive(ctx, uuid.New(), &yk); !errors.Is(err, season.ErrNotFound) {
		t.Fatalf("no Season: %v", err)
	}
	if nobody := uuid.New(); !errors.Is(c.seasons.Archive(ctx, year, &nobody), season.ErrForbidden) {
		t.Fatal("archived by nobody")
	}

	// The archive waits for a payment being recorded, then sees it.
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM seasons WHERE id = $1 FOR SHARE`, year); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO club_memberships (id, season_id, user_id, amount_kurus, method, received_on, linked_at, link_source)
		VALUES (gen_random_uuid(), $1, $2, 2000, 'cash', '2026-12-24', now(), 'write')`, year, member); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.seasons.Archive(context.Background(), year, &yk) }()
	c.blocked()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, season.ErrHasMemberships) {
		t.Fatalf("archived while a payment was written: %v", err)
	}
	history, err := c.store.History(ctx, member)
	if err != nil || len(history) != 1 {
		t.Fatalf("history %+v, %v", history, err)
	}
	if _, err := c.store.Cancel(ctx, history[0].ID, yk); err != nil {
		t.Fatal(err)
	}
	if err := c.seasons.Archive(ctx, year, &yk); !errors.Is(err, season.ErrHasMemberships) {
		t.Fatalf("archived with a cancelled record: %v", err)
	}
}
