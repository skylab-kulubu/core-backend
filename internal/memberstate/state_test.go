package memberstate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
)

func render(s *State) string {
	if s == nil {
		return "none"
	}
	var parts []string
	if s.Member {
		parts = append(parts, "member")
	}
	if s.YK {
		parts = append(parts, "yk")
	}
	if s.Erasing {
		parts = append(parts, "erasing")
	}
	return strings.Join(parts, "+")
}

// What core records after an answer, and the events the change makes
// (ADR-0071's 2026-12-04 addendum): each relation that changed makes its
// event; a person with none has no row; the erasure starts once and holds
// the Member and YK events back; a person erased leaves the record without
// an event, anyone else gone leaves as Member and YK.
func TestNext(t *testing.T) {
	t.Parallel()
	none := (*State)(nil)
	st := func(member, yk, erasing bool) *State {
		return &State{Member: member, YK: yk, Erasing: erasing, Version: 7}
	}
	found := func(member, yk bool) Answer { return Answer{Found: true, Member: member, YK: yk} }
	for name, c := range map[string]struct {
		stored *State
		answer Answer
		next   string
		events string
	}{
		"nobody stays nobody":          {none, found(false, false), "none", ""},
		"joins":                        {none, found(true, false), "member", "core.member.joined"},
		"joins YK as a Member":         {none, found(true, true), "member+yk", "core.member.joined core.yk.joined"},
		"YK outside UYELER":            {none, found(false, true), "yk", "core.yk.joined"},
		"enters YK":                    {st(true, false, false), found(true, true), "member+yk", "core.yk.joined"},
		"leaves YK":                    {st(true, true, false), found(true, false), "member", "core.yk.left"},
		"leaves the club":              {st(true, false, false), found(false, false), "none", "core.member.left"},
		"leaves both":                  {st(true, true, false), found(false, false), "none", "core.member.left core.yk.left"},
		"no change":                    {st(true, true, false), found(true, true), "member+yk", ""},
		"account gone":                 {st(true, true, false), Answer{}, "none", "core.member.left core.yk.left"},
		"unknown and gone":             {none, Answer{}, "none", ""},
		"erasure starts":               {st(true, true, false), Answer{Found: true, Erasing: true}, "member+yk+erasing", "core.account.erasure_started"},
		"erasure of a non-member":      {none, Answer{Found: true, Erasing: true}, "erasing", "core.account.erasure_started"},
		"erasure goes on":              {st(true, false, true), Answer{Found: true, Erasing: true}, "member+erasing", ""},
		"erasure done":                 {st(true, true, true), Answer{}, "none", ""},
		"erasure dropped (not normal)": {st(true, false, true), found(true, false), "member", ""},
	} {
		next, types := Next(c.stored, c.answer)
		if render(next) != c.next || strings.Join(types, " ") != c.events {
			t.Errorf("%s: %s %v, want %s %q", name, render(next), types, c.next, c.events)
		}
		if c.stored != nil && next == c.stored && len(types) > 0 {
			t.Errorf("%s: events without a change", name)
		}
	}
}

// The hourly pass marks everyone the trees and the record disagree on, and
// nobody else.
func TestStale(t *testing.T) {
	t.Parallel()
	id := func(n byte) uuid.UUID { return uuid.UUID{15: n} }
	tree := []TreeMember{
		{Sub: id(1), Member: true},                // recorded the same: no
		{Sub: id(2), Member: true, YK: true},      // recorded without YK: yes
		{Sub: id(3), Member: true},                // not recorded: yes
		{Sub: id(4), Member: true, Erasing: true}, // recorded erasing: no
		{Sub: id(5), YK: true, Erasing: true},     // recorded not erasing: yes
		{Sub: id(6), Member: true},                // recorded erasing (never stops): yes
		{Sub: id(7)},                              // no relation, not recorded: no
	}
	recorded := map[uuid.UUID]State{
		id(1): {Member: true},
		id(2): {Member: true},
		id(4): {Member: true, Erasing: true},
		id(5): {YK: true},
		id(6): {Member: true, Erasing: true},
		id(8): {Member: true},                // left every tree: yes
		id(9): {Member: true, Erasing: true}, // erased: yes
	}
	got := Stale(tree, recorded)
	slices.SortFunc(got, func(a, b uuid.UUID) int { return int(a[15]) - int(b[15]) })
	want := []uuid.UUID{id(2), id(3), id(5), id(6), id(8), id(9)}
	if !slices.Equal(got, want) {
		t.Fatalf("stale %v, want %v", got, want)
	}
}

func TestRetryWait(t *testing.T) {
	t.Parallel()
	for attempts, want := range map[int]string{0: "5s", 1: "5s", 2: "10s", 3: "20s", 7: "5m0s", 100: "5m0s"} {
		if got := RetryWait(attempts).String(); got != want {
			t.Errorf("%d: %s, want %s", attempts, got, want)
		}
	}
}

// A wake of the hourly pass within the gap after a forced pass is put off
// until the gap is over, never dropped; past the gap it forces a pass at
// once; a tick does not force.
func TestWaitPass(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	r := &Recorder{pass: make(chan struct{}, 1), now: func() time.Time { return now }}
	ctx := context.Background()
	var deferred <-chan time.Time
	r.WakeReconcile()
	if !r.waitPass(ctx, nil, &deferred, now.Add(-time.Hour)) {
		t.Fatal("a wake past the gap did not force a pass")
	}
	r.WakeReconcile()
	started := time.Now()
	if !r.waitPass(ctx, nil, &deferred, now.Add(-reconcileWakeGap+150*time.Millisecond)) {
		t.Fatal("a wake within the gap was dropped")
	}
	if waited := time.Since(started); waited < 100*time.Millisecond {
		t.Fatalf("a wake within the gap was not put off (%s)", waited)
	}
	tick := make(chan time.Time, 1)
	tick <- now
	if r.waitPass(ctx, tick, &deferred, now) {
		t.Fatal("a tick forced a pass")
	}
}

// The recorder's metrics name an event by its CloudEvents type, as the
// relay's and every consumer's do (one form), every type's series there
// from the start.
func TestRecorderMetricsAreByCloudEventsType(t *testing.T) {
	t.Parallel()
	r := NewRecorder(nil, nil, Options{})
	r.changes[coreevents.TypeYKLeft] = 2
	metrics := r.Prometheus()
	for _, typ := range coreevents.Types {
		want := 0
		if typ == coreevents.TypeYKLeft {
			want = 2
		}
		series := fmt.Sprintf("skylab_member_state_changes_total{type=%q} %d\n", coreevents.CloudType(typ), want)
		if !strings.Contains(metrics, series) {
			t.Errorf("no %q in:\n%s", series, metrics)
		}
	}
	if strings.Contains(metrics, `{type="core.`) {
		t.Errorf("a routing key as the type:\n%s", metrics)
	}
}
