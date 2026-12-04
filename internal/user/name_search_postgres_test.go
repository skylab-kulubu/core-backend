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
	// Every letter of the Latin blocks one by one, the Turkish ones and a
	// decomposed İ, and a name with non-Turkish capitals: Postgres and Go
	// fold alike.
	samples := []string{"Kıvanç", "KIVANÇ", "İlkay Işık", "ÇAĞRI ÖZÜŞ", "Âlim Ûmit Îrem", "Ayşe-Nur", "Zoë", "ÉLODIE", "ÅSA ØRSTED", "I\u0307LKAY", "i\u0307"}
	for r := rune(0x41); r <= 0x24f; r++ {
		samples = append(samples, string(r))
	}
	for _, name := range samples {
		var folded string
		if err := pool.QueryRow(ctx, `SELECT core_name_fold($1)`, name).Scan(&folded); err != nil {
			t.Fatal(err)
		}
		if folded != user.FoldName(name) {
			t.Errorf("%q (%U): Postgres %q, Go %q", name, []rune(name), folded, user.FoldName(name))
		}
	}
	if got := user.FoldName("ÉLODIE I\u0307lkay"); got != "élodie ilkay" {
		t.Fatalf("FoldName: %q", got)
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

	// The search's own query, on enough rows for the planner to choose,
	// with the prefix a parameter as the search sends it (a generic plan):
	// each folded name index serves its range (an Index Cond), not a scan
	// filtered afterwards.
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, first_name, last_name)
		SELECT gen_random_uuid(), 'filler' || n || '@example.test', 'Ad' || n, 'Soyad' || n FROM generate_series(1, 3000) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE users`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `PREPARE name_search(text, text, int) AS `+user.NameSearchSQL); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN EXECUTE name_search('kiv', 'kiv' || chr(1114111), 10)`)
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
	for _, want := range []string{"users_first_name_fold_idx", "users_last_name_fold_idx", "Index Cond"} {
		if !strings.Contains(plan.String(), want) {
			t.Fatalf("the plan has no %s:\n%s", want, plan.String())
		}
	}
	if strings.Contains(plan.String(), "Seq Scan") {
		t.Fatalf("the plan scans the table:\n%s", plan.String())
	}
}
