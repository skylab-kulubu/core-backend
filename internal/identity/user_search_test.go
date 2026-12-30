package identity_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func emails(people []identity.Person) string {
	out := make([]string, 0, len(people))
	for _, p := range people {
		out = append(out, p.Email)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// The panel searches at every pause in typing: a search reads core's rows
// and asks Keycloak once, never the whole realm.
func TestService_SearchUsersAsksKeycloakOnceAndNeverReadsTheRealm(t *testing.T) {
	t.Parallel()
	dir, store, svc := setup(t)
	ctx := context.Background()
	for range 5 {
		id := uuid.New()
		dir.PutUser(identity.Person{ID: id, Email: id.String() + "@example.test", FirstName: "Ada"})
		if _, _, err := store.Upsert(ctx, user.User{ID: id, Email: id.String() + "@example.test", FirstName: "Ada"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []authz.Principal{privileged(), formsReader()} {
		dir.Ops = nil
		found, err := svc.ListUsers(ctx, p, "ada")
		if err != nil || len(found) != 5 {
			t.Fatalf("%s: %d people, %v", p.ID, len(found), err)
		}
		if !slices.Equal(dir.Ops, []string{"SearchUsers"}) {
			t.Fatalf("%s: directory reads = %v, want one SearchUsers", p.ID, dir.Ops)
		}
	}
}

// Everyone the search found while it read the whole realm is still found:
// typed with or without the Turkish letters, with the full name, by a person
// core has no row for (just signed up, or disabled before core knew them)
// though Keycloak itself does not fold, and by the address Keycloak holds
// when core's row is behind it.
func TestService_SearchUsersFindsEveryoneTheRealmReadFound(t *testing.T) {
	t.Parallel()
	mem := identity.NewMemory()
	store := user.NewMemoryStore()
	svc := identity.NewServiceWithOptions(literalSearch{mem}, store, authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{})
	ctx := context.Background()
	put := func(first, last, keycloak, core string, disabled bool) {
		t.Helper()
		id := uuid.New()
		mem.PutUser(identity.Person{ID: id, Email: keycloak, FirstName: first, LastName: last, Username: keycloak})
		if disabled {
			if err := mem.DisableUser(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		if core == "" {
			return
		}
		if _, _, err := store.Upsert(ctx, user.User{ID: id, Email: core, FirstName: first, LastName: last, Username: keycloak}); err != nil {
			t.Fatal(err)
		}
	}
	put("Ayşe", "Yılmaz", "ay@example.test", "ay@example.test", false)
	put("İrem", "Işık", "row@example.test", "row@example.test", false)
	put("Irem", "IŞIK", "norow@example.test", "", false)
	put("İsmail", "Işıkoğlu", "disabled@example.test", "", true)
	put("Deniz", "Can", "new-address@example.test", "old-address@example.test", false)

	for q, want := range map[string]string{
		"Ayşe Yılmaz": "ay@example.test",
		"ayse yilmaz": "ay@example.test",
		"YILMAZ":      "ay@example.test",
		"irem":        "norow@example.test row@example.test",
		"İrem":        "norow@example.test row@example.test",
		"ışık":        "disabled@example.test norow@example.test row@example.test",
		"isik":        "disabled@example.test norow@example.test row@example.test",
		"irem ışık":   "norow@example.test row@example.test",
		"işıkoğlu":    "disabled@example.test",
		"new-address": "new-address@example.test",
		"norow@ex":    "norow@example.test",
		"yok böyle":   "",
	} {
		for _, p := range []authz.Principal{privileged(), formsReader()} {
			found, err := svc.ListUsers(ctx, p, q)
			if err != nil {
				t.Fatal(err)
			}
			if got := emails(found); got != want {
				t.Errorf("%s %q: %q, want %q", p.ID, q, got, want)
			}
		}
	}
}

// A users:read caller sees the limited entry and is found nobody by a field
// that entry leaves out; a caller who reads people whole searches those too.
func TestService_SearchUsersKeepsTheLimitedReadersFields(t *testing.T) {
	t.Parallel()
	dir, store, svc := setup(t)
	ctx := context.Background()
	id := uuid.New()
	dir.PutUser(identity.Person{ID: id, Email: "ada@example.test", FirstName: "Ada", LastName: "Lovelace", Username: "kontes"})
	if _, _, err := store.Upsert(ctx, user.User{
		ID: id, Email: "ada@example.test", FirstName: "Ada", LastName: "Lovelace", Username: "kontes",
		SchoolEmail: "okul@std.yildiz.edu.tr", SkyNumber: "SKY-0042",
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"kontes", "okul@std", "sky-0042"} {
		whole, err := svc.ListUsers(ctx, privileged(), q)
		if err != nil || len(whole) != 1 || whole[0].SchoolEmail != "okul@std.yildiz.edu.tr" || whole[0].SkyNumber != "SKY-0042" {
			t.Fatalf("privileged %q: %+v %v", q, whole, err)
		}
		limited, err := svc.ListUsers(ctx, formsReader(), q)
		if err != nil || len(limited) != 0 {
			t.Fatalf("users:read %q: %+v %v", q, limited, err)
		}
	}
	limited, err := svc.ListUsers(ctx, formsReader(), "ada")
	if err != nil || len(limited) != 1 {
		t.Fatalf("users:read: %+v %v", limited, err)
	}
	raw, err := json.Marshal(limited[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"kontes", "okul@std", "SKY-0042"} {
		if strings.Contains(string(raw), hidden) {
			t.Fatalf("the limited entry tells %q: %s", hidden, raw)
		}
	}
}

// The member candidates of a Group are found with the Turkish letters
// folded, still by the names alone.
func TestMemberCandidatesFoldTurkishLetters(t *testing.T) {
	t.Parallel()
	dir, store, svc := setup(t)
	ctx := context.Background()
	group, err := dir.CreateGroup(ctx, "", "WEBLAB")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Upsert(ctx, user.User{
		ID: uuid.New(), Email: "ada@example.test", FirstName: "İrem", LastName: "Işık", Username: "kontes", SkyNumber: "SKY-0042",
	}); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{
		"irem": 1, "ışık": 1, "isik": 1, "İrem Işık": 1, "irem isik": 1,
		"kontes": 0, "sky-0042": 0, "ada@exam": 0, "\u0307\u0307\u0307": 0,
	} {
		found, err := svc.MemberCandidates(ctx, privileged(), group.ID, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != want {
			t.Errorf("%q: %d people, want %d", q, len(found), want)
		}
	}
}
