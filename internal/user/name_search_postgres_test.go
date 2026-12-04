package user_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// SearchNames finds the active people whose given or family name starts
// with the prefix, both folded (Turkish letters as typed without a Turkish
// keyboard, any case), by family name, given name and id, as the memory
// store does; Postgres' core_name_fold folds as user.FoldName does, and the
// search reads the two folded name indexes.
func TestPostgresSearchNames(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Kıvanç", "KIVANÇ", "İlkay Işık", "ÇAĞRI ÖZÜŞ", "Âlim Ûmit Îrem", "Ayşe-Nur", "Zoë"} {
		var folded string
		if err := pool.QueryRow(ctx, `SELECT core_name_fold($1)`, name).Scan(&folded); err != nil {
			t.Fatal(err)
		}
		if folded != user.FoldName(name) {
			t.Errorf("%q: Postgres %q, Go %q", name, folded, user.FoldName(name))
		}
	}

	store := user.NewPostgresStore(pool)
	memory := user.NewMemoryStore()
	people := map[string]user.User{
		"kivanc": {FirstName: "Ayşe Nur", LastName: "Kıvanç"},
		"isik":   {FirstName: "İlkay", LastName: "Işık"},
		"kiv":    {FirstName: "Kıvılcım", LastName: "Acar"},
		"other":  {FirstName: "Mehmet", LastName: "Can"},
		"gone":   {FirstName: "Kıvanç", LastName: "Silinen"},
	}
	for key, u := range people {
		u.ID, u.Email = uuid.New(), key+"@example.test"
		people[key] = u
		stores := []user.Store{store, memory}
		if key == "gone" {
			// Only Postgres holds the row no longer active.
			stores = stores[:1]
		}
		for _, s := range stores {
			if _, _, err := s.Upsert(ctx, u); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, people["gone"].ID); err != nil {
		t.Fatal(err)
	}
	names := func(list []user.User) string {
		var out []string
		for _, u := range list {
			out = append(out, u.FirstName+" "+u.LastName)
		}
		return strings.Join(out, ", ")
	}
	for prefix, want := range map[string]string{
		"kiv":    "Kıvılcım Acar, Ayşe Nur Kıvanç",
		"KIV":    "Kıvılcım Acar, Ayşe Nur Kıvanç",
		"Kıv":    "Kıvılcım Acar, Ayşe Nur Kıvanç",
		"kivanc": "Ayşe Nur Kıvanç",
		"Kıvanç": "Ayşe Nur Kıvanç",
		"isik":   "İlkay Işık",
		"ilkay":  "İlkay Işık",
		"İLKAY":  "İlkay Işık",
		"ayse":   "Ayşe Nur Kıvanç",
		// A start of a name, not its middle.
		"vanc": "",
		"nur":  "",
		"":     "",
	} {
		for label, s := range map[string]interface {
			SearchNames(context.Context, string, int) ([]user.User, error)
		}{"postgres": store, "memory": memory} {
			got, err := s.SearchNames(ctx, prefix, 10)
			if err != nil {
				t.Fatalf("%s %q: %v", label, prefix, err)
			}
			if names(got) != want {
				t.Errorf("%s %q: %q, want %q", label, prefix, names(got), want)
			}
		}
	}
	got, err := store.SearchNames(ctx, "kiv", 1)
	if err != nil || names(got) != "Kıvılcım Acar" {
		t.Fatalf("limit 1: %q %v", names(got), err)
	}

	// Each folded name index serves its range (an Index Cond, not a scan
	// filtered afterwards), with the prefix a parameter as the search sends
	// it.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, stmt := range []string{`SET LOCAL enable_seqscan = off`, `SET LOCAL plan_cache_mode = force_generic_plan`} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for column, index := range map[string]string{"first_name": "users_first_name_fold_idx", "last_name": "users_last_name_fold_idx"} {
		name := "explain_" + column
		if _, err := tx.Exec(ctx, `PREPARE `+name+`(text, text) AS SELECT id FROM users WHERE account_state = 'active'
			AND core_name_fold(`+column+`) ~>=~ $1 AND core_name_fold(`+column+`) ~<~ $2`); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, `EXPLAIN EXECUTE `+name+`('kiv', 'kiv' || chr(1114111))`)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		rows.Close()
		if !strings.Contains(plan.String(), index) || !strings.Contains(plan.String(), "Index Cond") {
			t.Fatalf("%s: the range is not read through %s:\n%s", column, index, plan.String())
		}
	}
}
