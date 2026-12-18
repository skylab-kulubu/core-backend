package commpref_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func on(v bool) *bool { return &v }

// The store contract, on the table and in memory alike: a value replaces
// the category's row (the master switch and club rows too, whose key has
// NULLs), nil deletes it, erasure deletes every row of the person and a
// second erasure finds none, a deleted team's rows go.
func TestStores(t *testing.T) {
	pool := testpostgres.Start(t)
	if err := migrate.Apply(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	stores := map[string]commpref.Store{"postgres": commpref.NewPostgresStore(pool), "memory": commpref.NewMemoryStore()}
	for name, store := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			person, other := uuid.New(), uuid.New()
			now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
			all := []commpref.Category{
				commpref.Master(), commpref.Club(commpref.KindAnnouncement), commpref.Club(commpref.KindNews),
				commpref.Team("g-weblab", commpref.KindAnnouncement), commpref.Team("g-weblab", commpref.KindNews),
			}
			for _, enabled := range []bool{true, false} {
				var changes []commpref.Change
				for _, c := range all {
					changes = append(changes, commpref.Change{Channel: commpref.ChannelEmail, Category: c, Enabled: on(enabled)})
				}
				if err := store.Apply(ctx, person, changes, commpref.SourceAccountCenter, now); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Apply(ctx, person, []commpref.Change{{Channel: commpref.ChannelEmail, Category: commpref.Master(), Enabled: on(false)}}, commpref.SourceUnsubscribeLink, now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			rows, err := store.List(ctx, person)
			if err != nil || len(rows) != len(all) {
				t.Fatalf("rows = %+v %v", rows, err)
			}
			for _, row := range rows {
				if row.Enabled || row.Channel != commpref.ChannelEmail || !slices.Contains(all, row.Category) {
					t.Fatalf("row %+v", row)
				}
				if row.Category == commpref.Master() && (row.Source != commpref.SourceUnsubscribeLink || !row.UpdatedAt.Equal(now.Add(time.Hour))) {
					t.Fatalf("master row %+v", row)
				}
			}
			if err := store.Apply(ctx, person, []commpref.Change{{Channel: commpref.ChannelEmail, Category: commpref.Master()}, {Channel: commpref.ChannelEmail, Category: commpref.Club(commpref.KindNews)}, {Channel: commpref.ChannelEmail, Category: commpref.Team("g-weblab", commpref.KindNews)}}, commpref.SourceAccountCenter, now); err != nil {
				t.Fatal(err)
			}
			if rows, _ := store.List(ctx, person); len(rows) != 2 {
				t.Fatalf("after forgetting: %+v", rows)
			}
			if err := store.Apply(ctx, other, []commpref.Change{{Channel: commpref.ChannelEmail, Category: commpref.Team("g-airlab", commpref.KindNews), Enabled: on(true)}, {Channel: commpref.ChannelEmail, Category: commpref.Team("g-weblab", commpref.KindNews), Enabled: on(true)}}, commpref.SourceAdmin, now); err != nil {
				t.Fatal(err)
			}
			if subjects, err := store.Subjects(ctx); err != nil || len(subjects) != 2 || !slices.Contains(subjects, person) || !slices.Contains(subjects, other) {
				t.Fatalf("subjects = %v %v", subjects, err)
			}
			if ids, err := store.TeamGroupIDs(ctx); err != nil || !slices.Equal(ids, []string{"g-airlab", "g-weblab"}) {
				t.Fatalf("ids = %v %v", ids, err)
			}
			// The audience's reads: who chose a kind on a team,
			// and many people's rows at once.
			for _, c := range []struct {
				kind  commpref.Kind
				teams []string
				want  []uuid.UUID
			}{
				{commpref.KindNews, []string{"g-weblab"}, []uuid.UUID{other}},
				// person's WEBLAB duyuru row is off: no follow.
				{commpref.KindAnnouncement, []string{"g-weblab"}, nil},
				{commpref.KindNews, []string{"g-airlab", "g-weblab"}, []uuid.UUID{other}},
				{commpref.KindAnnouncement, []string{"g-airlab"}, nil},
				{commpref.KindNews, nil, nil},
			} {
				got, err := store.TeamChoosers(ctx, commpref.ChannelEmail, c.kind, c.teams)
				if err != nil || !slices.Equal(got, c.want) {
					t.Fatalf("choosers %s %v = %v %v", c.kind, c.teams, got, err)
				}
			}
			byPerson, err := store.ListPeople(ctx, []uuid.UUID{person, other, uuid.New()})
			if err != nil || len(byPerson) != 2 || len(byPerson[person]) != 2 || len(byPerson[other]) != 2 {
				t.Fatalf("list people = %+v %v", byPerson, err)
			}
			if n, err := store.DeleteTeams(ctx, []string{"g-weblab"}); err != nil || n != 2 {
				t.Fatalf("delete teams: %d %v", n, err)
			}
			if n, err := store.EraseSubject(ctx, person); err != nil || n != 1 {
				t.Fatalf("erase: %d %v", n, err)
			}
			if n, err := store.EraseSubject(ctx, person); err != nil || n != 0 {
				t.Fatalf("erase again: %d %v", n, err)
			}
			if rows, _ := store.List(ctx, other); len(rows) != 1 || rows[0].Source != commpref.SourceAdmin {
				t.Fatalf("other = %+v", rows)
			}
		})
	}

	// The table refuses a new row for a person being erased, and the
	// upsert of a row they already had: ON CONFLICT DO UPDATE runs the
	// BEFORE INSERT trigger too. Erasure still deletes the row.
	ctx := context.Background()
	users := user.NewPostgresStore(pool)
	holder := uuid.New()
	if _, _, err := user.NewService(users).Ensure(ctx, holder, user.Profile{Email: "pref-store@example.test"}); err != nil {
		t.Fatal(err)
	}
	prefs := commpref.NewPostgresStore(pool)
	master := func(v bool) []commpref.Change {
		return []commpref.Change{{Channel: commpref.ChannelEmail, Category: commpref.Master(), Enabled: on(v)}}
	}
	if err := prefs.Apply(ctx, holder, master(true), commpref.SourceAccountCenter, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, holder, nil); err != nil {
		t.Fatal(err)
	}
	for _, v := range []bool{false, true} {
		if err := prefs.Apply(ctx, holder, master(v), commpref.SourceUnsubscribeLink, time.Now()); !errors.Is(err, commpref.ErrSubjectInactive) {
			t.Fatalf("upsert %v of an existing row: %v", v, err)
		}
	}
	news := []commpref.Change{{Channel: commpref.ChannelEmail, Category: commpref.Club(commpref.KindNews), Enabled: on(false)}}
	if err := prefs.Apply(ctx, holder, news, commpref.SourceUnsubscribeLink, time.Now()); !errors.Is(err, commpref.ErrSubjectInactive) {
		t.Fatalf("new row: %v", err)
	}
	if rows, _ := prefs.List(ctx, holder); len(rows) != 1 || !rows[0].Enabled || rows[0].Source != commpref.SourceAccountCenter {
		t.Fatalf("the refused upsert changed the row: %+v", rows)
	}
	if n, err := prefs.EraseSubject(ctx, holder); err != nil || n != 1 {
		t.Fatalf("erase: %d %v", n, err)
	}
}

// The Event notifications' choices on the table: every switch keeps its row
// beside the News ones, a combination outside them is refused by the table
// too, the read for a send takes everyone in one query, and erasure deletes
// the rows.
func TestEventChoicesOnTheTable(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := commpref.NewPostgresStore(pool)
	svc := commpref.NewService(commpref.Config{}, store, nil, nil)
	person, silent := uuid.New(), uuid.New()
	apply := func(ch commpref.Channel, c commpref.Category, enabled *bool) error {
		return store.Apply(ctx, person, []commpref.Change{{Channel: ch, Category: c, Enabled: enabled}}, commpref.SourceAccountCenter, time.Now())
	}
	switches := []struct {
		ch commpref.Channel
		c  commpref.Category
	}{
		{commpref.ChannelEmail, commpref.Master()}, {commpref.ChannelPush, commpref.Master()},
		{commpref.ChannelPush, commpref.Event(commpref.KindUpdates)}, {commpref.ChannelPush, commpref.Event(commpref.KindReminders)},
		{commpref.ChannelPush, commpref.Event(commpref.KindMessages)}, {commpref.ChannelEmail, commpref.Event(commpref.KindMessages)},
	}
	for _, s := range switches {
		for range 2 {
			if err := apply(s.ch, s.c, on(false)); err != nil {
				t.Fatalf("%s on %s: %v", s.c, s.ch, err)
			}
		}
	}
	rows, err := store.List(ctx, person)
	if err != nil || len(rows) != len(switches) {
		t.Fatalf("rows %+v %v", rows, err)
	}
	for _, refused := range []struct {
		ch commpref.Channel
		c  commpref.Category
	}{
		{commpref.ChannelEmail, commpref.Event(commpref.KindUpdates)}, {commpref.ChannelEmail, commpref.Event(commpref.KindReminders)},
		{commpref.ChannelPush, commpref.Club(commpref.KindNews)}, {commpref.ChannelPush, commpref.Team("g-weblab", commpref.KindNews)},
		{commpref.ChannelPush, commpref.Event(commpref.KindNews)}, {"sms", commpref.Master()},
	} {
		if err := apply(refused.ch, refused.c, on(false)); err == nil {
			t.Errorf("the table takes %s on %s", refused.c, refused.ch)
		}
	}

	// Push's master switch back on leaves the three choices; the messages'
	// e-mail is forgotten.
	if err := apply(commpref.ChannelPush, commpref.Master(), on(true)); err != nil {
		t.Fatal(err)
	}
	if err := apply(commpref.ChannelEmail, commpref.Event(commpref.KindMessages), nil); err != nil {
		t.Fatal(err)
	}
	got, err := svc.EventChannels(ctx, commpref.KindMessages, []uuid.UUID{person, silent})
	if err != nil || !slices.Equal(got[person], []commpref.Channel{commpref.ChannelEmail}) ||
		!slices.Equal(got[silent], []commpref.Channel{commpref.ChannelEmail, commpref.ChannelPush}) {
		t.Fatalf("channels %v %v", got, err)
	}

	if n, err := store.EraseSubject(ctx, person); err != nil || n != int64(len(switches)-1) {
		t.Fatalf("erased %d %v", n, err)
	}
	if got, err := svc.EventChannels(ctx, commpref.KindUpdates, []uuid.UUID{person}); err != nil || len(got[person]) != 2 {
		t.Fatalf("after erasure %v %v", got, err)
	}
}
