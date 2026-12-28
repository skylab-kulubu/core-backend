package consoleaudit_test

import (
	"reflect"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/consoleaudit"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

func TestPostgresCursor(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	store := consoleaudit.NewPostgresStore(pool)
	if _, ok, err := store.Load(t.Context()); ok || err != nil {
		t.Fatalf("before the first pass: %t %v", ok, err)
	}
	const day = 1766409600000
	for _, want := range []consoleaudit.Cursor{
		{Time: day, IDs: []string{}},
		{Time: day, IDs: []string{"e1", "e2"}, AccountsSince: day + 1},
		{Time: day + 2, IDs: []string{"e3"}, AccountsSince: day + 1},
		{Time: day + 2, IDs: []string{"e3"}},
	} {
		if err := store.Save(t.Context(), want); err != nil {
			t.Fatal(err)
		}
		if got, ok, err := store.Load(t.Context()); !ok || err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%+v, %t, %v; want %+v", got, ok, err, want)
		}
	}
}
