package migrate_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

// The Seasons there are take the membership columns without a value, and the
// release before goes on writing them. A year is whole or not set, two never
// share a day, and a membership is one person's payment that is only linked,
// cancelled or cleared. Down refuses while there is one.
func TestClubMembershipsMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261224920000", "20261224920100"
	down := readDown(t, version+"_club_memberships.down.sql")
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	refused := func(what, constraint string, err error) {
		t.Helper()
		if _, got := pgCode(err); got != constraint {
			t.Errorf("%s: %v, want a violation of %s", what, err, constraint)
		}
	}
	rerun := func(want int) {
		t.Helper()
		must(`DELETE FROM schema_migrations WHERE version IN (` + version + `, ` + validate + `)`)
		r, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(r.Applied) != want || !recorded(t, pool, version) || !recorded(t, pool, validate) {
			t.Fatalf("wanted %d applications: %+v, %v", want, r, err)
		}
	}
	rerun(0)
	// A later migration's table names a membership.
	must(readDown(t, "20261226100000_club_membership_renewal_mail.down.sql"))

	// Seasons written before the migration, two of them of the same days.
	for range 2 {
		must(down)
	}
	person, year, next := uuid.New(), uuid.New(), uuid.New()
	must(`INSERT INTO users (id, email, first_name, last_name) VALUES ($1, 'person@example.test', 'A', 'B')`, person)
	for _, id := range []uuid.UUID{year, next} {
		must(`INSERT INTO seasons (id, name, start_date, end_date, active) VALUES ($1, '2026-2027', '2026-09-01', '2027-06-30', true)`, id)
	}
	rerun(2)
	var valid, set int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_constraint WHERE conrelid = 'seasons'::regclass AND conname LIKE 'seasons_membership_%' AND convalidated),
		(SELECT count(*) FROM seasons WHERE num_nonnulls(membership_starts_on, membership_ends_on, membership_fee_kurus, membership_payment_note, membership_updated_by, membership_updated_at) > 0)`).
		Scan(&valid, &set); err != nil || valid != 3 || set != 0 {
		t.Fatalf("%d constraints hold, %d Seasons have a value: %v", valid, set, err)
	}
	// The release before: what it writes to a Season.
	must(`UPDATE seasons SET name = 'Güz', start_date = NULL, end_date = NULL, active = false, updated_at = now() WHERE id = $1`, next)
	must(`UPDATE seasons SET archived_at = COALESCE(archived_at, now()), archived_by = CASE WHEN archived_at IS NULL THEN $2 ELSE archived_by END WHERE id = $1`, next, person)
	must(`UPDATE seasons SET archived_at = NULL, archived_by = NULL WHERE id = $1`, next)

	for what, sql := range map[string]string{
		"a first day alone":         `UPDATE seasons SET membership_starts_on = '2026-09-01' WHERE id = $1`,
		"a year without a fee":      `UPDATE seasons SET membership_starts_on = '2026-09-01', membership_ends_on = '2027-08-31' WHERE id = $1`,
		"a year that costs nothing": `UPDATE seasons SET membership_starts_on = '2026-09-01', membership_ends_on = '2027-08-31', membership_fee_kurus = 0 WHERE id = $1`,
		"a note alone":              `UPDATE seasons SET membership_payment_note = 'elden' WHERE id = $1`,
		"an empty note":             `UPDATE seasons SET membership_starts_on = '2026-09-01', membership_ends_on = '2027-08-31', membership_fee_kurus = 2000, membership_payment_note = ' ' WHERE id = $1`,
		"a long note":               `UPDATE seasons SET membership_starts_on = '2026-09-01', membership_ends_on = '2027-08-31', membership_fee_kurus = 2000, membership_payment_note = repeat('ğ', 301) WHERE id = $1`,
		"a year that ends first":    `UPDATE seasons SET membership_starts_on = '2027-09-01', membership_ends_on = '2027-08-31', membership_fee_kurus = 2000 WHERE id = $1`,
	} {
		refused(what, "seasons_membership_check", exec(sql, year))
	}
	const open = `UPDATE seasons SET membership_starts_on = $2::date, membership_ends_on = $3::date, membership_fee_kurus = 2000, membership_updated_by = $4 WHERE id = $1`
	must(open, year, "2026-09-01", "2027-08-31", person)
	refused("a year on another's last day", "seasons_membership_year_excl", exec(open, next, "2027-08-31", "2028-08-31", person))
	if err := exec(open, next, "2027-09-01", "2028-08-31", uuid.New()); !subjectlock.IsInactiveAccountReference(err) {
		t.Errorf("a year set by nobody: %v", err)
	}
	must(open, next, "2027-09-01", "2028-08-31", person)
	// An archived Season's days are free.
	must(`UPDATE seasons SET archived_at = now() WHERE id = $1`, next)
	spare := uuid.New()
	must(`INSERT INTO seasons (id, name) VALUES ($1, 'Yedek')`, spare)
	must(open, spare, "2027-09-01", "2028-08-31", nil)
	refused("back over another's days", "seasons_membership_year_excl", exec(`UPDATE seasons SET archived_at = NULL WHERE id = $1`, next))
	// Its settings alone do not hold the rollback.
	must(down)
	rerun(2)
	must(open, year, "2026-09-01", "2027-08-31", nil)

	// insert writes a record on an account or an address, with extra columns.
	insert := func(id, account, name, email any, columns, values string) error {
		linked := `NULL, NULL`
		if account != nil {
			linked = `now(), 'write'`
		}
		return exec(`INSERT INTO club_memberships (id, season_id, user_id, person_name, person_email, linked_at, link_source, received_on, recorded_by`+columns+`)
			VALUES ($1, $2, $3, $4, $5, `+linked+`, '2026-10-02', $6`+values+`)`, id, year, account, name, email, person)
	}
	const paid, how = `, amount_kurus, method`, `, 2000, 'cash'`
	own, waiting := uuid.New(), uuid.New()
	for _, c := range []struct {
		what, constraint string
		err              error
	}{
		{"nobody", "club_memberships_person_check", insert(uuid.New(), nil, nil, nil, paid, how)},
		{"an address without a name", "club_memberships_person_check", insert(uuid.New(), nil, nil, "a@example.test", paid, how)},
		{"an account and an address", "club_memberships_person_check", insert(uuid.New(), person, "A B", "a@example.test", paid, how)},
		{"an address as it was typed", "club_memberships_person_email_check", insert(uuid.New(), nil, "A B", "A@example.test", paid, how)},
		{"free", "club_memberships_amount_kurus_check", insert(uuid.New(), person, nil, nil, paid, `, 0, 'cash'`)},
		{"another method", "club_memberships_method_check", insert(uuid.New(), person, nil, nil, paid, `, 2000, 'card'`)},
		{"cancelled by somebody, never", "club_memberships_cancellation_check", insert(uuid.New(), person, nil, nil, paid+`, cancelled_by`, how+`, $6`)},
		{"the key itself", "club_memberships_request_hash_check", insert(uuid.New(), person, nil, nil, paid+`, request_hash`, how+`, 'stant-1'`)},
	} {
		refused(c.what, c.constraint, c.err)
	}
	if err := insert(uuid.New(), uuid.New(), nil, nil, paid, how); !subjectlock.IsInactiveAccountReference(err) {
		t.Errorf("no such account: %v", err)
	}
	key := strings.Repeat("a", 64)
	if err := insert(own, person, nil, nil, paid+`, request_hash`, how+`, '`+key+`'`); err != nil {
		t.Fatal(err)
	}
	if err := insert(waiting, nil, "Bekleyen Kişi", "bekleyen@example.test", paid, how); err != nil {
		t.Fatal(err)
	}
	refused("a second one on the account", "club_memberships_season_user_key", insert(uuid.New(), person, nil, nil, paid, how))
	refused("a second one on the address", "club_memberships_season_email_key", insert(uuid.New(), nil, "Başka Ad", "bekleyen@example.test", paid, how))
	refused("the same key", "club_memberships_request_key", insert(uuid.New(), nil, "Başka Ad", "baska@example.test", paid+`, request_hash`, how+`, '`+key+`'`))
	if err := exec(`DELETE FROM seasons WHERE id = $1`, year); err == nil {
		t.Error("a Season with payments was deleted")
	}

	for what, sql := range map[string]string{
		"another amount":            `UPDATE club_memberships SET amount_kurus = 1 WHERE id = $1`,
		"another day":               `UPDATE club_memberships SET received_on = '2026-10-03' WHERE id = $1`,
		"another method":            `UPDATE club_memberships SET method = 'transfer' WHERE id = $1`,
		"another key":               `UPDATE club_memberships SET request_hash = repeat('b', 64) WHERE id = $1`,
		"another name":              `UPDATE club_memberships SET person_name = 'Başka Ad' WHERE id = $1`,
		"another address":           `UPDATE club_memberships SET person_email = 'baska@example.test' WHERE id = $1`,
		"the record itself deleted": `DELETE FROM club_memberships WHERE id = $1`,
	} {
		refused(what, "club_memberships_append_only", exec(sql, waiting))
	}
	// Repeats the account's, then linked to it once that one is cancelled:
	// the name and address go with the link.
	must(`UPDATE club_memberships SET duplicate_of = $2 WHERE id = $1`, waiting, own)
	const link = `UPDATE club_memberships SET user_id = $2, person_name = NULL, person_email = NULL, duplicate_of = NULL, linked_at = now(), link_source = 'sync' WHERE id = $1`
	refused("a second one on the account by its link", "club_memberships_season_user_key", exec(link, waiting, person))
	must(`UPDATE club_memberships SET cancelled_at = now(), cancelled_by = $2 WHERE id = $1`, own, person)
	refused("a cancellation taken back", "club_memberships_append_only", exec(`UPDATE club_memberships SET cancelled_at = NULL, cancelled_by = NULL WHERE id = $1`, own))
	must(link, waiting, person)
	refused("a link moved", "club_memberships_append_only", exec(`UPDATE club_memberships SET person_name = 'A B', person_email = 'a@example.test', user_id = NULL, linked_at = NULL, link_source = NULL WHERE id = $1`, waiting))
	// The retention of a record nobody opened an account for: the name and
	// address go, the payment stays, a cancelled one's too.
	expired := uuid.New()
	if err := insert(expired, nil, "Yanlış Kişi", "yanlis@example.test", paid, how); err != nil {
		t.Fatal(err)
	}
	must(`UPDATE club_memberships SET cancelled_at = now() WHERE id = $1`, expired)
	must(`UPDATE club_memberships SET person_name = NULL, person_email = NULL, person_expired_at = now() WHERE id = $1`, expired)
	refused("an end of retention taken back", "club_memberships_append_only", exec(`UPDATE club_memberships SET person_expired_at = now() + interval '1 day' WHERE id = $1`, expired))

	if err := exec(down); err == nil || !strings.Contains(err.Error(), "club memberships exist") {
		t.Fatalf("down over a payment: %v", err)
	}
	must(`ALTER TABLE club_memberships DISABLE TRIGGER club_memberships_append_only`)
	must(`DELETE FROM club_memberships`)
	must(down)
	rerun(2)
	rerun(0)
}
