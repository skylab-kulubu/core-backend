package instagramimport

import (
	"context"
	"testing"
	"time"
)

// The pacer lets Limit uploads through in any Window, then waits for the
// oldest to leave it; time is the test's.
func TestPacerKeepsTheLimitInTheWindow(t *testing.T) {
	clock := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	var slept []time.Duration
	p := &Pacer{Limit: 3, Window: 10 * time.Minute, Now: func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			clock = clock.Add(d)
			return nil
		}}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := p.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(time.Minute)
	}
	if len(slept) != 0 {
		t.Fatalf("slept %v within the limit", slept)
	}
	// The fourth, 3 minutes after the first: it waits the 7 minutes left.
	if err := p.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if len(slept) != 1 || slept[0] != 7*time.Minute {
		t.Fatalf("slept %v, want [7m]", slept)
	}
	// A quiet window later the limit is whole again.
	clock = clock.Add(time.Hour)
	for i := 0; i < 3; i++ {
		if err := p.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(slept) != 1 {
		t.Fatalf("slept %v after a quiet hour", slept)
	}
}

// Reserve waits until n uploads fit in the window together, counting none:
// an Event's images then go up without a wait between them.
func TestPacerReserveMakesRoomForAnEvent(t *testing.T) {
	clock := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	var slept []time.Duration
	p := &Pacer{Limit: 3, Window: 10 * time.Minute, Now: func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			clock = clock.Add(d)
			return nil
		}}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := p.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(time.Minute)
	}
	// Two in the window: one more fits at once.
	if err := p.Reserve(ctx, 1); err != nil || len(slept) != 0 {
		t.Fatalf("reserve 1: %v, slept %v", err, slept)
	}
	// Three need both to leave: the second leaves 9 minutes from now.
	if err := p.Reserve(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if len(slept) != 1 || slept[0] != 9*time.Minute {
		t.Fatalf("slept %v, want [9m]", slept)
	}
	for i := 0; i < 3; i++ {
		if err := p.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(slept) != 1 {
		t.Fatalf("the reserved uploads waited: %v", slept)
	}
	// More than the limit reserves the limit.
	clock = clock.Add(time.Hour)
	if err := p.Reserve(ctx, 500); err != nil || len(slept) != 1 {
		t.Fatalf("reserve 500 on an empty window: %v, slept %v", err, slept)
	}
}

func TestPacerStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	clock := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	p := &Pacer{Limit: 1, Window: time.Hour, Now: func() time.Time { return clock }, Sleep: sleep}
	if err := p.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(ctx); err == nil {
		t.Fatal("waited past a cancelled context")
	}
}

// The import's own pacer is 90 in 10 minutes, under the person's 100.
func TestNewPacerIsNinetyInTenMinutes(t *testing.T) {
	p := NewPacer()
	if p.Limit != 90 || p.Window != 10*time.Minute {
		t.Fatalf("%d in %s", p.Limit, p.Window)
	}
}
