package user_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The people searches find a part of the name, the full name included, typed
// with or without the Turkish letters and in any case; SearchLimit, and
// ListDirectory with NamesOnly, never by a field besides the e-mail and the
// names, which also take no place under the limit. The memory store answers
// the same.
func TestPostgresPeopleSearchFoldsTurkishLetters(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	store := user.NewPostgresStore(pool)
	memory := user.NewMemoryStore()
	for _, u := range []user.User{
		{Email: "ay@example.test", FirstName: "Ayşe", LastName: "Yılmaz", Username: "ay", SkyNumber: "SKY-0001"},
		{Email: "ir@example.test", FirstName: "İrem", LastName: "Işık", Username: "ir", SkyNumber: "SKY-0002", SchoolEmail: "okul@std.yildiz.edu.tr"},
		{Email: "bu@example.test", FirstName: "BURAK", LastName: "IŞIK", Username: "ada_yildiz", SkyNumber: "SKY-0003"},
		{Email: "zo@example.test", FirstName: "Zoë", LastName: "Zengin", Username: "zo", SkyNumber: "SKY-0004"},
		// By last name before Zoë: they hold "zo" in the username alone.
		{Email: "a1@example.test", FirstName: "Can", LastName: "Acar", Username: "zo1", SkyNumber: "SKY-0005"},
		{Email: "a2@example.test", FirstName: "Can", LastName: "Acar", Username: "zo2", SkyNumber: "SKY-0006"},
	} {
		u.ID = uuid.New()
		for _, s := range []user.Store{store, memory} {
			if _, _, err := s.Upsert(ctx, u); err != nil {
				t.Fatal(err)
			}
		}
	}
	emails := func(list []user.User) string {
		out := make([]string, 0, len(list))
		for _, u := range list {
			out = append(out, strings.TrimSuffix(u.Email, "@example.test"))
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	type searcher interface {
		user.Store
		SearchLimit(context.Context, string, int) ([]user.User, error)
	}
	for _, c := range []struct{ q, whole, names string }{
		{"Ayşe Yılmaz", "ay", "ay"},
		{"ayse yilmaz", "ay", "ay"},
		{" AYŞE ", "ay", "ay"},
		{"irem", "ir", "ir"},
		{"İREM", "ir", "ir"},
		{"ışık", "bu ir", "bu ir"},
		{"isik", "bu ir", "bu ir"},
		{"Işı", "bu ir", "bu ir"},
		{"rem ış", "ir", "ir"},
		{"zoë", "zo", "zo"},
		{"zo", "a1 a2 zo", "zo"},
		{"okul@std", "ir", ""},
		{"sky-0001", "ay", ""},
		{"ada_y", "bu", ""},
		// The query is text, not a pattern.
		{"%", "", ""},
		{"a_@", "", ""},
		{"\u0307", "", ""},
	} {
		for label, s := range map[string]searcher{"postgres": store, "memory": memory} {
			found, err := s.Search(ctx, c.q)
			if err != nil {
				t.Fatalf("%s %q: %v", label, c.q, err)
			}
			if got := emails(found); got != c.whole {
				t.Errorf("%s Search(%q) = %q, want %q", label, c.q, got, c.whole)
			}
			limited, err := s.SearchLimit(ctx, c.q, 2)
			if err != nil {
				t.Fatalf("%s %q: %v", label, c.q, err)
			}
			if got := emails(limited); got != c.names {
				t.Errorf("%s SearchLimit(%q) = %q, want %q", label, c.q, got, c.names)
			}
			for namesOnly, want := range map[bool]string{false: c.whole, true: c.names} {
				page, err := s.ListDirectory(ctx, user.DirectoryQuery{Query: c.q, NamesOnly: namesOnly, Limit: 10})
				if err != nil {
					t.Fatalf("%s %q: %v", label, c.q, err)
				}
				if got := emails(page.Users); got != want || page.Total != len(page.Users) {
					t.Errorf("%s ListDirectory(%q, names only %v) = %d %q, want %q", label, c.q, namesOnly, page.Total, got, want)
				}
			}
		}
	}
}
