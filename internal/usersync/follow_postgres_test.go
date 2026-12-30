package usersync_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/usersync"
)

var followSince = time.Date(2026, 10, 18, 21, 0, 0, 0, time.UTC)

// seedRow opens a row that has a Sky number, not welcomed.
func seedRow(t *testing.T, pool *pgxpool.Pool, email, first, last, school, sky string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, email, first_name, last_name, school_email, sky_number, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now() - interval '1 day')`, id, email, first, last, school, sky); err != nil {
		t.Fatal(err)
	}
	return id
}

func updatedAt(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(context.Background(), `SELECT updated_at FROM users WHERE id = $1`, id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func followPass(t *testing.T, pool *pgxpool.Pool, dir usersync.Directory, mailer usersync.Mailer) usersync.Report {
	t.Helper()
	w := usersync.New(dir, user.NewService(user.NewPostgresStore(pool)), usersync.NewPostgres(pool), mailer,
		usersync.Config{Enabled: true, Interval: time.Minute, WelcomeSince: followSince}, nil)
	report, err := w.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func wantPerson(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, email, first, last, school string) {
	t.Helper()
	got, err := user.NewPostgresStore(pool).Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != email || got.FirstName != first || got.LastName != last || got.SchoolEmail != school {
		t.Fatalf("row %q %q %q %q, want %q %q %q %q", got.Email, got.FirstName, got.LastName, got.SchoolEmail, email, first, last, school)
	}
}

// Keycloak owns the e-mail, the names and the School e-mail: the row follows
// what changed there, keeps what Keycloak has none of, and is not written
// again once it is the same. No Welcome mail goes for a change of address.
func TestPostgresPassFollowsKeycloak(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	old := followSince.Add(-24 * time.Hour)
	moved := seedRow(t, pool, "ali@std.yildiz.edu.tr", "ali", "v", "", "SKY-0000001")
	blank := seedRow(t, pool, "ayse@example.com", "Ayşe", "Yılmaz", "ayse@std.yildiz.edu.tr", "SKY-0000002")
	same := seedRow(t, pool, "can@example.com", "Can", "Demir", "", "SKY-0000003")
	dir := pageDir{
		{ID: moved, Email: "ali@example.com", FirstName: "Ali", LastName: "Veli", SchoolEmail: "ali@std.yildiz.edu.tr", Enabled: true, CreatedAt: &old},
		{ID: blank, Email: "", FirstName: " ", LastName: "", Enabled: true, CreatedAt: &old},
		{ID: same, Email: "can@example.com", FirstName: "Can", LastName: "Demir", Enabled: true, CreatedAt: &old},
	}
	untouched := []time.Time{updatedAt(t, pool, blank), updatedAt(t, pool, same)}
	mailer := &sentMail{}

	followPass(t, pool, dir, mailer)
	wantPerson(t, pool, moved, "ali@example.com", "Ali", "Veli", "ali@std.yildiz.edu.tr")
	wantPerson(t, pool, blank, "ayse@example.com", "Ayşe", "Yılmaz", "ayse@std.yildiz.edu.tr")
	if !updatedAt(t, pool, blank).Equal(untouched[0]) || !updatedAt(t, pool, same).Equal(untouched[1]) {
		t.Fatal("a row that is as Keycloak has it was written")
	}

	written := updatedAt(t, pool, moved)
	followPass(t, pool, dir, mailer)
	if !updatedAt(t, pool, moved).Equal(written) {
		t.Fatal("the second pass wrote the row again")
	}
	if len(mailer.sent) != 0 {
		t.Fatalf("%d Welcome mails for a changed address", len(mailer.sent))
	}
}

// A row being erased keeps its addresses: account erasure reads them
// (account.NewErasureAddresses). Before a deletion the row holds the current
// Primary e-mail alone, so an address the person left no longer counts
// against them, nor makes a fourth address erasure refuses.
func TestPostgresPassAndErasureAddresses(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	store := user.NewPostgresStore(pool)
	old := followSince.Add(-24 * time.Hour)
	const left, primary, school, personal = "left@example.org", "new@example.com", "ali@std.yildiz.edu.tr", "ali@example.net"
	active := seedRow(t, pool, left, "Ali", "Veli", school, "SKY-0000001")
	pending := seedRow(t, pool, left, "ali", "v", school, "SKY-0000002")
	if _, err := store.RequestDeletion(ctx, pending, nil); err != nil {
		t.Fatal(err)
	}
	person := func(id uuid.UUID) identity.Person {
		return identity.Person{ID: id, Email: primary, FirstName: "Ali", LastName: "Veli", SchoolEmail: school, Enabled: true, CreatedAt: &old}
	}
	addresses := func(id uuid.UUID, keycloak ...string) ([]string, error) {
		return account.NewErasureAddresses(heldAddresses(keycloak), store).ErasureAddresses(ctx, id)
	}
	if got, err := addresses(active, primary, school, personal); err == nil {
		t.Fatalf("four addresses before the pass: %v", got)
	}

	followPass(t, pool, pageDir{person(active), person(pending)}, nil)

	if got, err := addresses(active, primary, school, personal); err != nil || !slices.Equal(got, []string{primary, school, personal}) {
		t.Fatalf("addresses after the pass %v %v", got, err)
	}
	wantPerson(t, pool, pending, left, "ali", "v", school)
	if got, err := addresses(pending, primary, school); err != nil || !slices.Equal(got, []string{primary, school, left}) {
		t.Fatalf("addresses of the person being erased %v %v", got, err)
	}
}

type heldAddresses []string

func (h heldAddresses) UserAddresses(context.Context, uuid.UUID) ([]string, error) {
	return slices.Clone(h), nil
}

// readingDir answers the page it read, then runs after: what happens in core
// between Keycloak's answer and the pass's writes.
type readingDir struct {
	pageDir
	after func()
}

func (d readingDir) UsersPage(ctx context.Context, first, max int) ([]identity.Person, error) {
	page, err := d.pageDir.UsersPage(ctx, first, max)
	d.after()
	return page, err
}

// The Account center and the panel write a name to Keycloak, then to core.
// A pass that read Keycloak before that must not put the old name back; the
// next pass, which reads the new one, has nothing to do.
func TestPostgresPassKeepsAWriteNewerThanItsRead(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	users := user.NewService(user.NewPostgresStore(pool))
	old := followSince.Add(-24 * time.Hour)
	id := seedRow(t, pool, "old@example.com", "Ali", "Eski", "", "SKY-0000001")
	stale := identity.Person{ID: id, Email: "old@example.com", FirstName: "Ali", LastName: "Eski", Enabled: true, CreatedAt: &old}
	fresh := stale
	fresh.Email, fresh.LastName = "new@example.com", "Yeni"

	report := followPass(t, pool, readingDir{pageDir{stale}, func() {
		if _, _, err := users.Ensure(ctx, id, user.Profile{Email: fresh.Email}); err != nil {
			t.Error(err)
		}
		if _, err := users.Patch(ctx, id, user.ProfilePatch{LastName: &fresh.LastName}); err != nil {
			t.Error(err)
		}
	}}, nil)
	wantPerson(t, pool, id, "new@example.com", "Ali", "Yeni", "")
	if report.Deferred != 1 {
		t.Fatalf("report %+v, want the row left to the next pass", report)
	}

	written := updatedAt(t, pool, id)
	followPass(t, pool, pageDir{fresh}, nil)
	wantPerson(t, pool, id, "new@example.com", "Ali", "Yeni", "")
	if !updatedAt(t, pool, id).Equal(written) {
		t.Fatal("the next pass wrote a row that is the same")
	}
}

// One row the database refuses is counted and the others are written. The
// schema has no unique address; the index stands for any refusal.
func TestPostgresPassGoesOnAfterARefusedRow(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	if _, err := pool.Exec(context.Background(), `CREATE UNIQUE INDEX one_address ON users (email)`); err != nil {
		t.Fatal(err)
	}
	first, second, third := followSince.Add(-3*time.Hour), followSince.Add(-2*time.Hour), followSince.Add(-time.Hour)
	seedRow(t, pool, "taken@example.com", "Can", "Demir", "", "SKY-0000001")
	refused := seedRow(t, pool, "a@example.com", "Ada", "Kaya", "", "SKY-0000002")
	written := seedRow(t, pool, "b@example.com", "Ece", "Kaya", "", "SKY-0000003")
	last := seedRow(t, pool, "c@example.com", "Efe", "Kaya", "", "SKY-0000004")
	report := followPass(t, pool, pageDir{
		{ID: refused, Email: "taken@example.com", FirstName: "Ada", LastName: "Kaya", Enabled: true, CreatedAt: &first},
		{ID: written, Email: "b2@example.com", FirstName: "Ece", LastName: "Kaya", Enabled: true, CreatedAt: &second},
		{ID: last, Email: "c@example.com", FirstName: "Efe", LastName: "Ak", Enabled: true, CreatedAt: &third},
	}, nil)
	wantPerson(t, pool, refused, "a@example.com", "Ada", "Kaya", "")
	wantPerson(t, pool, written, "b2@example.com", "Ece", "Kaya", "")
	wantPerson(t, pool, last, "c@example.com", "Efe", "Ak", "")
	if report.Errors != 1 {
		t.Fatalf("report %+v, want one error", report)
	}
}
