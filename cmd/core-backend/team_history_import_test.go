package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A command that cannot run is refused before it reads the source, the
// database or Keycloak.
func TestTeamHistoryImportFlags(t *testing.T) {
	t.Parallel()
	needed := []string{"-source", "-", "-team", "TESTLAB", "-season", "2025-2026"}
	for _, args := range [][]string{
		nil, {"-source", "-"}, append([]string{"extra"}, needed...), append([]string{"-meeting-minutes", "0"}, needed...),
		append([]string{"-sub-team", "cv"}, needed...), append([]string{"-datetime-zone", "Nowhere/At_all"}, needed...),
		append([]string{"-added-by", "somebody"}, needed...), append([]string{"-timestamp-zone", "Nowhere/At_all"}, needed...), append([]string{"-leave-out", "1,x"}, needed...), append([]string{"-unknown"}, needed...),
	} {
		var out bytes.Buffer
		if code := runTeamHistoryImport(args, func(string) string { return "" }, strings.NewReader(""), &out); code != 2 {
			t.Errorf("%v: exit %d (%s)", args, code, out.String())
		}
	}
	var out bytes.Buffer
	if code := runTeamHistoryImport(needed, func(string) string { return "" }, strings.NewReader(""), &out); code != 2 || !strings.Contains(out.String(), "DATABASE_URL") {
		t.Fatalf("without settings: exit %d %q", code, out.String())
	}
}

// A failure is told by its kind: a database's or Keycloak's own words may
// quote a value.
func TestErrorKindQuotesNothing(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		errors.New("GET /users?email=gizli@example.test: refused"),
		fmt.Errorf("write: %w", &pgconn.PgError{Code: "23505", Message: "gizli", Detail: "Key (email)=(gizli)", ConstraintName: "team_courses_pkey"}),
		&pgconn.PgError{Code: "22P02", Message: `invalid input syntax for type uuid: "gizli"`},
	} {
		if got := errorKind(err); got == "" || strings.Contains(got, "gizli") {
			t.Errorf("%q", got)
		}
	}
}
