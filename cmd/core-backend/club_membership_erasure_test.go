package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestClubMembershipErasureArguments(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{"no database": nil, "a flag it has not": {"-force"}, "an argument": {"apply"}} {
		var out bytes.Buffer
		if code := runClubMembershipErasure(args, env(nil), &out); code != 2 || out.Len() == 0 {
			t.Errorf("%s: exit %d, %q", name, code, out.String())
		}
	}
}

// The command counts without -apply and clears with it; it prints numbers,
// never an account.
func TestClubMembershipErasureCommand(t *testing.T) {
	ctx := t.Context()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	erased, year := uuid.New(), uuid.New()
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, email, first_name, last_name) VALUES ($1, 'silinen@example.test', 'Silinen', 'Kişi')`, []any{erased}},
		{`INSERT INTO seasons (id, name, membership_starts_on, membership_ends_on, membership_fee_kurus) VALUES ($1, '2026-2027', '2026-09-01', '2027-08-31', 2000)`, []any{year}},
		{`INSERT INTO club_memberships (id, season_id, user_id, amount_kurus, method, received_by, received_on, linked_at, link_source)
			VALUES (gen_random_uuid(), $1, $2, 2000, 'cash', $2, '2026-10-02', now(), 'write')`, []any{year, erased}},
		{`UPDATE users SET account_state = 'anonymized', email = '', first_name = '', last_name = '', anonymized_at = now() WHERE id = $1`, []any{erased}},
	} {
		if _, err := pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	users := user.NewPostgresStore(pool)
	for _, run := range []struct {
		apply bool
		left  int
		says  []string
	}{
		{false, 1, []string{"dry run", "erased accounts: 1", "as the member: 1", "or set: 1"}},
		{true, 0, []string{"cleared", "erased accounts: 1", "as the member: 1", "or set: 1"}},
		{true, 0, []string{"cleared", "erased accounts: 0", "as the member: 0", "or set: 0"}},
	} {
		var out bytes.Buffer
		if code := eraseLeftClubMemberships(ctx, users, run.apply, &out); code != 0 {
			t.Fatalf("%+v: exit %d, %q", run, code, out.String())
		}
		for _, line := range run.says {
			if !strings.Contains(out.String(), line) {
				t.Errorf("%+v printed %q", run, out.String())
			}
		}
		if strings.Contains(out.String(), erased.String()) {
			t.Errorf("the account is in the output: %q", out.String())
		}
		var left int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM club_memberships WHERE user_id = $1 AND received_by = $1`, erased).Scan(&left); err != nil || left != run.left {
			t.Fatalf("%+v left %d, %v", run, left, err)
		}
	}
}
