package user

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/ytu"
)

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// userCols reads the Media the profile links with the profile, in one
// lookup (media.LinkedImageSQL): its key and its size addresses
// (withLinkedPicture).
var userCols = `id, email, first_name, last_name, username, school_email, sky_number, COALESCE(student_card_uid, ''), linkedin, university, faculty, department, ytu_linked, phone, profile_picture_id, profile_picture_url, (SELECT ` + media.LinkedImageSQL("m") + ` FROM media m WHERE m.id = profile_picture_id), account_state, deletion_requested_at, anonymized_at, created_at, updated_at`

func scanUser(row interface{ Scan(dest ...any) error }) (User, error) {
	var u User
	err := row.Scan(
		&u.ID, &u.Email, &u.FirstName, &u.LastName, &u.Username, &u.SchoolEmail, &u.SkyNumber, &u.StudentCardUID,
		&u.Linkedin, &u.University, &u.Faculty, &u.Department, &u.YTULinked, &u.Phone, &u.ProfilePictureID, &u.ProfilePictureURL, &u.ProfilePicture,
		&u.AccountState, &u.DeletionRequestedAt, &u.AnonymizedAt,
		&u.CreatedAt, &u.UpdatedAt,
	)
	return withStudentCardStatus(withLinkedPicture(u)), err
}

// withLinkedPicture reads the profile picture from the Media the profile
// links (its object key), not from profile_picture_url: an address stored
// there before (https://cdn…) must not outlive a change of the configured
// base. The column is still read for a picture with no Media, and written
// with the key. A linked Media that is waiting for its malware scan, or was
// rejected by it, has no address (its key is empty).
func withLinkedPicture(u User) User {
	if u.ProfilePicture != nil {
		u.ProfilePictureURL = u.ProfilePicture.Key()
	}
	return u
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	return u, nil
}

// CanAttribute reports whether activity from a valid bearer may be linked to
// this subject. Only a current active Core identity is attributable; a deletion
// marker keeps the answer false even after the user tombstone is hard-purged.
func (s *PostgresStore) CanAttribute(ctx context.Context, id uuid.UUID) (bool, error) {
	state, err := s.AttributionState(ctx, id)
	return state == AttributionAllowed, err
}

func (s *PostgresStore) AttributionState(ctx context.Context, id uuid.UUID) (AttributionState, error) {
	var active, blocked bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND account_state = 'active'),
		       EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id = $1)
	`, id).Scan(&active, &blocked)
	if err != nil {
		return "", err
	}
	if blocked {
		return AttributionBlocked, nil
	}
	if active {
		return AttributionAllowed, nil
	}
	return AttributionAnonymous, nil
}

func (s *PostgresStore) Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Account, error) {
	out := make(map[uuid.UUID]Account)
	if len(ids) == 0 {
		return out, nil
	}
	// The wanted ids are named subject so that userCols reads the users
	// row: a person without one is read only for the deletion marker.
	rows, err := s.pool.Query(ctx, `
		SELECT wanted.subject,
		       users.id IS NOT NULL,
		       COALESCE(users.account_state <> 'active', false)
		         OR EXISTS (SELECT 1 FROM account_deletion_requests r WHERE r.subject_id = wanted.subject),
		       `+userCols+`
		FROM unnest($1::uuid[]) AS wanted(subject)
		LEFT JOIN users ON users.id = wanted.subject
	`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var a Account
		head := []any{&id, &a.Stored, &a.Blocked}
		if err := rows.Scan(append(head, make([]any, len(rows.FieldDescriptions())-len(head))...)...); err != nil {
			return nil, err
		}
		if a.Stored {
			if a.User, err = scanUser(prefixedRow{rows: rows, head: head}); err != nil {
				return nil, err
			}
		}
		if a.Stored || a.Blocked {
			out[id] = a
		}
	}
	return out, rows.Err()
}

// prefixedRow scans the columns after head into what Scan is given, as
// scanUser reads a row that begins with other columns.
type prefixedRow struct {
	rows pgx.Rows
	head []any
}

func (r prefixedRow) Scan(dest ...any) error {
	return r.rows.Scan(append(slices.Clone(r.head), dest...)...)
}

func (s *PostgresStore) Upsert(ctx context.Context, u User) (User, bool, error) {
	var created bool
	err := s.pool.QueryRow(ctx, `
		INSERT INTO users (id, email, first_name, last_name, username, school_email, sky_number)
		SELECT $1, $2, $3, $4, $5, $6, $7
		WHERE NOT EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id = $1)
		ON CONFLICT (id) DO UPDATE SET
			-- Account Center's token carries no e-mail claim; keep the stored address.
			email = CASE
				WHEN excluded.email <> '' THEN excluded.email
				ELSE users.email
			END,
			first_name = users.first_name,
			last_name = users.last_name,
			username = CASE
				WHEN excluded.username <> '' THEN excluded.username
				ELSE users.username
			END,
			school_email = CASE
				WHEN excluded.school_email <> '' THEN excluded.school_email
				ELSE users.school_email
			END,
			-- A stored Sky number is never replaced: of two concurrent first
			-- requests that both assigned one, the first stored stays, and
			-- RETURNING gives it to the second to write back to Keycloak.
			sky_number = CASE
				WHEN users.sky_number <> '' THEN users.sky_number
				ELSE excluded.sky_number
			END,
			updated_at = now()
		WHERE users.account_state = 'active'
		RETURNING `+userCols+`, (xmax = 0)
	`, u.ID, u.Email, u.FirstName, u.LastName, u.Username, u.SchoolEmail, u.SkyNumber).Scan(
		&u.ID, &u.Email, &u.FirstName, &u.LastName, &u.Username, &u.SchoolEmail, &u.SkyNumber, &u.StudentCardUID,
		&u.Linkedin, &u.University, &u.Faculty, &u.Department, &u.YTULinked, &u.Phone, &u.ProfilePictureID, &u.ProfilePictureURL, &u.ProfilePicture,
		&u.AccountState, &u.DeletionRequestedAt, &u.AnonymizedAt,
		&u.CreatedAt, &u.UpdatedAt, &created,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, false, ErrAccountBlocked
	}
	if isUnique(err) {
		return User{}, false, ErrConflict
	}
	if err != nil {
		return User{}, false, err
	}
	return withStudentCardStatus(withLinkedPicture(u)), created, nil
}

func (s *PostgresStore) UpdateProfile(ctx context.Context, u User) (User, error) {
	got, err := scanUser(s.pool.QueryRow(ctx, `
		UPDATE users SET
			first_name = $2,
			last_name = $3,
			linkedin = $4,
			university = CASE WHEN ytu_linked THEN university ELSE $5 END,
			faculty = CASE WHEN ytu_linked THEN faculty ELSE $6 END,
			department = CASE WHEN ytu_linked THEN department ELSE $7 END,
			phone = $8,
			profile_picture_id = $9,
			profile_picture_url = $10,
			updated_at = now()
		WHERE id = $1 AND account_state = 'active'
		RETURNING `+userCols,
		u.ID, u.FirstName, u.LastName, u.Linkedin, u.University, u.Faculty, u.Department, u.Phone,
		u.ProfilePictureID, u.ProfilePictureURL,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		var state AccountState
		stateErr := s.pool.QueryRow(ctx, `SELECT account_state FROM users WHERE id = $1`, u.ID).Scan(&state)
		if stateErr == nil && state != AccountActive {
			return User{}, ErrAccountBlocked
		}
		return User{}, ErrNotFound
	}
	return got, err
}

func (s *PostgresStore) SetYTUProfile(ctx context.Context, id uuid.UUID, p ytu.Profile) (User, error) {
	got, err := scanUser(s.pool.QueryRow(ctx, `
		UPDATE users SET
			university = $2,
			faculty = $3,
			department = $4,
			ytu_linked = true,
			updated_at = now()
		WHERE id = $1 AND account_state = 'active'
		RETURNING `+userCols,
		id, p.University, p.Faculty, p.Department,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		var state AccountState
		stateErr := s.pool.QueryRow(ctx, `SELECT account_state FROM users WHERE id = $1`, id).Scan(&state)
		if stateErr == nil && state != AccountActive {
			return User{}, ErrAccountBlocked
		}
		return User{}, ErrNotFound
	}
	return got, err
}

func (s *PostgresStore) Search(ctx context.Context, q string) ([]User, error) {
	return s.search(ctx, q, 0)
}

func (s *PostgresStore) SearchLimit(ctx context.Context, q string, limit int) ([]User, error) {
	return s.search(ctx, q, limit)
}

func (s *PostgresStore) search(ctx context.Context, q string, limit int) ([]User, error) {
	needle := strings.TrimSpace(q)
	rows, err := s.pool.Query(ctx, `
		SELECT `+userCols+`
		FROM users
		WHERE account_state = 'active' AND (
		   lower(email) LIKE '%' || lower($1) || '%'
		   OR lower(school_email) LIKE '%' || lower($1) || '%'
		   OR lower(sky_number) LIKE '%' || lower($1) || '%'
		   OR lower(username) LIKE '%' || lower($1) || '%'
		   OR lower(first_name) LIKE '%' || lower($1) || '%'
		   OR lower(last_name) LIKE '%' || lower($1) || '%'
		   OR lower(first_name || ' ' || last_name) LIKE '%' || lower($1) || '%')
		ORDER BY last_name, first_name, email
		LIMIT CASE WHEN $2 > 0 THEN $2 ELSE NULL END
	`, needle, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// directorySearch is search's match; directoryNameSearch the e-mail and
// names part of it alone (DirectoryQuery.NamesOnly).
const (
	directorySearch = `(
		   lower(email) LIKE '%' || lower($1) || '%'
		   OR lower(school_email) LIKE '%' || lower($1) || '%'
		   OR lower(sky_number) LIKE '%' || lower($1) || '%'
		   OR lower(username) LIKE '%' || lower($1) || '%'
		   OR lower(first_name) LIKE '%' || lower($1) || '%'
		   OR lower(last_name) LIKE '%' || lower($1) || '%'
		   OR lower(first_name || ' ' || last_name) LIKE '%' || lower($1) || '%')`
	directoryNameSearch = `(
		   lower(email) LIKE '%' || lower($1) || '%'
		   OR lower(first_name) LIKE '%' || lower($1) || '%'
		   OR lower(last_name) LIKE '%' || lower($1) || '%'
		   OR lower(first_name || ' ' || last_name) LIKE '%' || lower($1) || '%')`
)

func (s *PostgresStore) ListDirectory(ctx context.Context, q DirectoryQuery) (DirectoryPage, error) {
	match := directorySearch
	if q.NamesOnly {
		match = directoryNameSearch
	}
	var since *time.Time
	if !q.CreatedSince.IsZero() {
		since = &q.CreatedSince
	}
	where := `account_state = 'active'
		AND ($1 = '' OR ` + match + `)
		AND (NOT $2 OR school_email = '')
		AND ($3::timestamptz IS NULL OR created_at >= $3)`
	needle := strings.TrimSpace(q.Query)
	page := DirectoryPage{Users: make([]User, 0)}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE `+where,
		needle, q.NoSchoolEmail, since,
	).Scan(&page.Total); err != nil {
		return DirectoryPage{}, err
	}
	if page.Total == 0 || q.Offset >= page.Total {
		return page, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+userCols+`
		FROM users
		WHERE `+where+`
		ORDER BY created_at DESC, id
		OFFSET $4 LIMIT $5
	`, needle, q.NoSchoolEmail, since, q.Offset, q.Limit)
	if err != nil {
		return DirectoryPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return DirectoryPage{}, err
		}
		page.Users = append(page.Users, u)
	}
	return page, rows.Err()
}

func (s *PostgresStore) FindByEmail(ctx context.Context, email string) ([]User, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+userCols+`
		FROM users
		WHERE account_state = 'active' AND lower(email) = lower($1)
		ORDER BY created_at
	`, strings.TrimSpace(email))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ErasingAddresses are those of addresses (trimmed, lower case) that are the
// e-mail or the school e-mail of an account being erased. An erased account
// holds none.
func (s *PostgresStore) ErasingAddresses(ctx context.Context, addresses []string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT lower(btrim(a)) FROM users, unnest(ARRAY[email, school_email]) a
		WHERE account_state = 'deletion_pending' AND btrim(a) <> '' AND lower(btrim(a)) = ANY($1)
	`, addresses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// FindBySchoolEmail is the active accounts whose school e-mail is email
// (the attendance QR's page finds a member's Ticket by it,
// docs/guest-self-check-in.md).
func (s *PostgresStore) FindBySchoolEmail(ctx context.Context, email string) ([]User, error) {
	want := strings.TrimSpace(email)
	out := make([]User, 0)
	if want == "" {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+userCols+`
		FROM users
		WHERE account_state = 'active' AND school_email <> '' AND lower(school_email) = lower($1)
		ORDER BY created_at
	`, want)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *PostgresStore) FindByStudentCardUID(ctx context.Context, uid string) (User, error) {
	if uid == "" {
		return User{}, ErrNotFound
	}
	u, err := scanUser(s.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE account_state = 'active' AND student_card_uid = $1`, uid))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *PostgresStore) SetStudentCardUID(ctx context.Context, id uuid.UUID, uid string) (User, error) {
	var uidArg any
	if uid == "" {
		uidArg = nil
	} else {
		uidArg = uid
	}
	got, err := scanUser(s.pool.QueryRow(ctx, `
		UPDATE users SET student_card_uid = $2, updated_at = now()
		WHERE id = $1 AND account_state = 'active'
		RETURNING `+userCols, id, uidArg))
	if isUnique(err) {
		return User{}, ErrConflict
	}
	if errors.Is(err, pgx.ErrNoRows) {
		var state AccountState
		stateErr := s.pool.QueryRow(ctx, `SELECT account_state FROM users WHERE id = $1`, id).Scan(&state)
		if stateErr == nil && state != AccountActive {
			return User{}, ErrAccountBlocked
		}
		return User{}, ErrNotFound
	}
	return got, err
}

func (s *PostgresStore) NextSkyNumber(ctx context.Context) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(881991)`); err != nil {
		return "", err
	}
	var max int
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(CAST(SUBSTRING(sky_number FROM 5) AS INTEGER)), 0)
		FROM users
		WHERE sky_number ~ '^SKY-[0-9]+$'
	`).Scan(&max); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return FormatSkyNumber(max + 1)
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func (s *PostgresStore) RequestDeletion(ctx context.Context, id uuid.UUID, requestedBy *uuid.UUID) (DeletionRequest, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DeletionRequest{}, err
	}
	defer tx.Rollback(ctx)
	lockIDs := []uuid.UUID{id}
	if requestedBy != nil {
		lockIDs = append(lockIDs, *requestedBy)
	}
	if err := subjectlock.LockMany(ctx, tx, lockIDs...); err != nil {
		return DeletionRequest{}, err
	}
	if existing, err := scanDeletionRequest(tx.QueryRow(ctx, `SELECT `+deletionRequestCols+` FROM account_deletion_requests WHERE subject_id = $1`, id)); err == nil {
		return existing, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return DeletionRequest{}, err
	}

	var state AccountState
	if err := tx.QueryRow(ctx, `SELECT account_state FROM users WHERE id = $1 FOR UPDATE`, id).Scan(&state); errors.Is(err, pgx.ErrNoRows) {
		return DeletionRequest{}, ErrNotFound
	} else if err != nil {
		return DeletionRequest{}, err
	}
	if state != AccountActive {
		return DeletionRequest{}, ErrAccountBlocked
	}

	requestID := uuid.New()
	var request DeletionRequest
	err = tx.QueryRow(ctx, `
		INSERT INTO account_deletion_requests (id, subject_id, requested_by)
		VALUES ($1, $2, $3)
		ON CONFLICT (subject_id) DO UPDATE SET subject_id = excluded.subject_id
		RETURNING `+deletionRequestCols+`
	`, requestID, id, requestedBy).Scan(
		&request.ID, &request.SubjectID, &request.RequestedBy, &request.Status, &request.AttemptCount,
		&request.NextAttemptAt, &request.LeaseUntil, &request.LeaseToken, &request.ProfileMediaID,
		&request.LastErrorCode, &request.CreatedAt, &request.UpdatedAt, &request.CompletedAt, &request.PlatformBlockedAt,
	)
	if subjectlock.IsInactiveAccountReference(err) {
		return DeletionRequest{}, ErrAccountBlocked
	}
	if err != nil {
		return DeletionRequest{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_deletion_outbox (id, request_id, subject_id, available_at)
		VALUES ($1, $2, $3, 'infinity'::timestamptz)
		ON CONFLICT (request_id) DO NOTHING
	`, uuid.New(), request.ID, request.SubjectID); err != nil {
		return DeletionRequest{}, err
	}
	// Insert the marker while a self-requester is still active so the actor
	// trigger can validate and preserve its audit attribution. The marker and
	// state transition remain invisible until this transaction commits.
	stateTag, err := tx.Exec(ctx, `
		UPDATE users
		SET account_state = 'deletion_pending',
			deletion_requested_at = COALESCE(deletion_requested_at, now()),
			updated_at = now()
		WHERE id = $1 AND account_state = 'active'
	`, id)
	if err != nil {
		return DeletionRequest{}, err
	}
	if stateTag.RowsAffected() != 1 {
		return DeletionRequest{}, ErrAccountBlocked
	}
	if err := tx.Commit(ctx); err != nil {
		return DeletionRequest{}, err
	}
	return request, nil
}

// AnonymizeAccount erases core's personal data of the person in one
// transaction. emails are the addresses the person holds outside core's row
// (Keycloak's Primary, School and Personal e-mail); with the row's own
// addresses, read under the same row lock, they select core's guest data to
// clear: guest tickets lose name, e-mail and phone, ownerless certificates
// lose the recipient e-mail. The addresses are used for this transaction only
// and written nowhere.
func (s *PostgresStore) AnonymizeAccount(ctx context.Context, id uuid.UUID, at time.Time, emails []string) error {
	_, err := s.AnonymizeAccountCounted(ctx, id, at, emails)
	return err
}

// FormRespondentsErasedCount is the anonymize_core proof's count of the
// person's Unticketed respondent rows deleted (docs/form-respondents.md):
// their account's and their addresses'.
const FormRespondentsErasedCount = "form_respondents_deleted"

// AnonymizeAccountCounted is AnonymizeAccount answering the counts the
// completion proof keeps for anonymize_core (FormRespondentsErasedCount and
// News's, news_erasure.go): numbers only, never an address. A person
// anonymized already answers none.
func (s *PostgresStore) AnonymizeAccountCounted(ctx context.Context, id uuid.UUID, at time.Time, emails []string) (map[string]int64, error) {
	counts := map[string]int64{}
	err := s.anonymizeAccount(ctx, id, at, emails, counts)
	return counts, err
}

func (s *PostgresStore) anonymizeAccount(ctx context.Context, id uuid.UUID, at time.Time, emails []string, counts map[string]int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Take the strongest required table locks in one deterministic order before
	// any row lock. SHARE ROW EXCLUSIVE blocks profile/reference writers while
	// being self-exclusive, so concurrent anonymizers serialize instead of each
	// taking SHARE and deadlocking while upgrading for the users UPDATE.
	if _, err := tx.Exec(ctx, `
		LOCK TABLE events, event_images, users, certificate_templates, certificate_template_versions, club_memberships
		IN SHARE ROW EXCLUSIVE MODE
	`); err != nil {
		return err
	}

	if err := lockNews(ctx, tx, id); err != nil {
		return err
	}

	var state AccountState
	var profileMediaID *uuid.UUID
	var email, schoolEmail string
	if err := tx.QueryRow(ctx, `SELECT account_state, profile_picture_id, email, school_email FROM users WHERE id = $1 FOR UPDATE`, id).Scan(&state, &profileMediaID, &email, &schoolEmail); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if state == AccountAnonymized {
		return tx.Commit(ctx)
	}
	if state != AccountDeletionPending {
		return ErrInvalid
	}
	addresses := slices.Concat(emails, []string{email, schoolEmail})
	if err := lockCompetitionSubmissions(ctx, tx, id, normalizedAddresses(addresses)); err != nil {
		return err
	}
	// Detach the organizer and the key scoped to them. Keep the Event's
	// message, status and counts. Follow delivery's message-before-Ticket
	// lock order, before clearGuestData removes the address.
	if _, err := tx.Exec(ctx, `UPDATE event_messages SET created_by=NULL, request_hash=NULL WHERE created_by=$1`, id); err != nil {
		return err
	}
	// A reservation uses a share lock on the Ticket. Wait for it before
	// taking the snapshot that clears its temporary recipient data.
	var tickets []uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT ARRAY(
        SELECT id FROM tickets WHERE owner_id=$1 OR (owner_id IS NULL AND guest_email<>''
            AND lower(btrim(guest_email))=ANY($2::text[])) ORDER BY id FOR UPDATE)`, id, normalizedAddresses(addresses)).Scan(&tickets); err != nil {
		return err
	}
	if len(tickets) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE event_message_sends
            SET pending_hash=NULL,pending_email_off=NULL,pending_attempt=NULL
            WHERE ticket_id=ANY($1::uuid[]) AND pending_hash IS NOT NULL`, tickets); err != nil {
			return err
		}
		// The published competition results lose the person's name in every
		// version; the place and score stay (docs/competitions.md "Result
		// publication"). Before the Tickets lose their owner and address, and
		// with them held: a publication holds them too, so no name lands
		// after this. A team's name is not the person's; theirs among its
		// members is.
		if _, err := tx.Exec(ctx, `
			UPDATE competition_result_rows SET display_name = NULL, name_state = 'erased'
			WHERE name_state = 'shown' AND entrant_id IN (
				SELECT e.id FROM competition_entrants e
				JOIN competition_entrant_members m ON m.entrant_id = e.id
				WHERE e.kind = 'individual' AND m.ticket_id = ANY($1::uuid[]))`, tickets); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_result_members SET display_name = NULL, name_state = 'erased'
			WHERE name_state = 'shown' AND ticket_id = ANY($1::uuid[])`, tickets); err != nil {
			return err
		}
	}
	emptied, err := eraseCompetitionSubmissions(ctx, tx, id, tickets)
	if err != nil {
		return err
	}
	if err := eraseCompetitionJudging(ctx, tx, id, tickets, emptied); err != nil {
		return err
	}
	if err := eraseCompetitionPredictions(ctx, tx, id); err != nil {
		return err
	}
	if err := clearGuestData(ctx, tx, addresses, at); err != nil {
		return err
	}
	// The person's Unticketed respondent rows (docs/form-respondents.md):
	// their account's, and a guest's of any of their addresses.
	respondents, err := tx.Exec(ctx, `
		DELETE FROM event_form_respondents WHERE user_id = $1 OR email = ANY($2::text[])`, id, normalizedAddresses(addresses))
	if err != nil {
		return err
	}
	counts[FormRespondentsErasedCount] = respondents.RowsAffected()
	if _, err := tx.Exec(ctx, `
		UPDATE competitors
		SET user_id = NULL, withdrawn_at = COALESCE(withdrawn_at, $2), withdrawn_by = NULL, updated_at = $2
		WHERE user_id = $1
	`, id, at); err != nil {
		return err
	}
	// Before the uploader goes: record every upload for erase_profile_media
	// and clear every upload's file name. The
	// current profile picture stays with profile_media_id unless it is
	// shared (below).
	if err := media.RecordAccountErasure(ctx, tx, id, profileMediaID, at); err != nil {
		return err
	}
	statements := []string{
		`UPDATE media SET uploaded_by = NULL WHERE uploaded_by = $1`,
		// Feedback invites (docs/event-feedback.md): the person's Tickets'
		// go before the Tickets lose their owner; the counts stay.
		`DELETE FROM feedback_invites WHERE ticket_id IN (SELECT id FROM tickets WHERE owner_id = $1)`,
		// A raffle keeps the person's Tickets' places (ids, docs/raffle.md);
		// a forfeit's reason may name them, so it goes before the Tickets
		// lose their owner.
		`UPDATE event_raffle_entries SET forfeit_reason = NULL
		WHERE forfeit_reason IS NOT NULL AND ticket_id IN (SELECT id FROM tickets WHERE owner_id = $1)`,
		// The Tickets' Notifications not sent yet (docs/ticket-created-notification.md).
		`DELETE FROM ticket_notifications WHERE ticket_id IN (SELECT id FROM tickets WHERE owner_id = $1)`,
		// A place on a waiting list goes with the person: the
		// waitlisted Ticket is cancelled before it loses its owner, so no
		// promotion gives a place to nobody (docs/event-capacity.md).
		`UPDATE tickets SET status = 'cancelled', status_changed_at = now(), waitlisted_at = NULL,
			cancelled_at = now(), cancelled_by = 'holder', updated_at = now()
		WHERE owner_id = $1 AND status = 'waitlisted'`,
		// The Ticket stays, anonymous: its page and Ticket QR stop working
		// (no access key, a new QR version; docs/ticket-access-key-and-code.md).
		// The operator's cancellation reason may name the person: it goes too,
		// as does the forms answer the Ticket came from (Forms' id of it).
		// A guest Ticket linked to the account (docs/guest-account-links.md)
		// loses its guest name, e-mail and phone as well, whichever address
		// linked it: the person's guest data is the account's once linked.
		`UPDATE tickets SET owner_id = NULL, access_key = NULL, qr_version = qr_version + 1, cancel_reason = NULL, form_response_id = NULL,
			guest_first_name = '', guest_last_name = '', guest_email = '', guest_phone_number = '',
			guest_university = '', guest_department = '', guest_grade = '',
			owner_linked_at = NULL, owner_link_source = NULL
		WHERE owner_id = $1`,
		`UPDATE certificates SET owner_id = NULL, recipient_email = '', owner_linked_at = NULL, owner_link_source = NULL WHERE owner_id = $1`,
		`DELETE FROM event_door_staff WHERE user_id = $1`,
		// An Event's Co-organizer person goes with the account; who added a
		// row is forgotten, the row stays (docs/co-organizers.md).
		`DELETE FROM event_co_organizers WHERE user_id = $1`,
		`UPDATE event_co_organizers SET added_by = NULL WHERE added_by = $1`,
		// Their Co-organizer mails not sent yet go; who made a change is
		// forgotten (docs/co-organizers.md#mails).
		`DELETE FROM co_organizer_notifications WHERE user_id = $1`,
		`UPDATE co_organizer_notifications SET actor_id = NULL WHERE actor_id = $1`,
		// Venue entries stay with their Tickets (docs/venue-entry.md); the
		// door staff who wrote one is forgotten.
		`UPDATE venue_entries SET by_user_id = NULL WHERE by_user_id = $1`,
		// So is who wrote a Check-in, and who wrote or took back a door
		// mark taken back (door_undos); the marks stay.
		`UPDATE ticket_checkins SET by_user_id = NULL WHERE by_user_id = $1`,
		`UPDATE door_undos SET by_user_id = NULL WHERE by_user_id = $1`,
		`UPDATE door_undos SET undone_by = NULL WHERE undone_by = $1`,
		`UPDATE urls SET created_by = NULL WHERE created_by = $1`,
		`UPDATE url_hits
		SET user_id = NULL, ip = '', user_agent = '', referer = '',
			utm_source = '', utm_medium = '', utm_campaign = '', utm_term = '', utm_content = ''
		WHERE user_id = $1`,
		`UPDATE events SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE events SET published_by = NULL WHERE published_by = $1`,
		`UPDATE events SET cancelled_by = NULL WHERE cancelled_by = $1`,
		`UPDATE event_days SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE sessions SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE seasons SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE competitors SET withdrawn_by = NULL WHERE withdrawn_by = $1`,
		`UPDATE media SET deleted_by = NULL WHERE deleted_by = $1`,
		`UPDATE urls SET disabled_by = NULL WHERE disabled_by = $1`,
		`UPDATE certificate_templates SET created_by = NULL WHERE created_by = $1`,
		`UPDATE certificate_template_versions SET published_by = NULL WHERE published_by = $1`,
		`UPDATE certificate_template_bindings SET updated_by = NULL WHERE updated_by = $1`,
		// A team's certificate font stays the team's (docs/certificate-fonts.md).
		`UPDATE certificate_fonts SET uploaded_by = NULL WHERE uploaded_by = $1`,
		`UPDATE certificate_event_state SET attendance_finalized_by = NULL WHERE attendance_finalized_by = $1`,
		`UPDATE certificate_batches SET requested_by = NULL WHERE requested_by = $1`,
		// Who drew a raffle (with their request's Idempotency-Key's digest)
		// or forfeited a place is forgotten; the raffle stays
		// (docs/raffle.md).
		`UPDATE event_raffles SET drawn_by = NULL, request_hash = NULL WHERE drawn_by = $1`,
		`UPDATE event_raffle_entries SET forfeited_by = NULL WHERE forfeited_by = $1`,
		`UPDATE event_raffle_entries SET promoted_by = NULL WHERE promoted_by = $1`,
		// Who made or revoked an attendance display link is forgotten; the
		// link stays its Event's (docs/attendance-display.md).
		`UPDATE attendance_displays SET created_by = NULL WHERE created_by = $1`,
		`UPDATE attendance_displays SET revoked_by = NULL WHERE revoked_by = $1`,
		// An organizer's form pulls and send-all jobs (docs/form-respondents.md)
		// forget who asked.
		`UPDATE form_pulls SET requested_by = NULL WHERE requested_by = $1`,
		`UPDATE respondent_ticket_jobs SET requested_by = NULL WHERE requested_by = $1`,
		`UPDATE account_deletion_requests SET requested_by = NULL WHERE requested_by = $1`,
		// Competition actors (ADR-0068): the ledger keeps every score and
		// reason, without who wrote or revoked it. Its append-only trigger
		// lets an actor column go NULL, and each actor column has its own
		// guard, so clearing one does not check the other again.
		`UPDATE competitions SET created_by = NULL WHERE created_by = $1`,
		`UPDATE competitions SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE competition_series SET created_by = NULL WHERE created_by = $1`,
		`UPDATE competition_series SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE competition_audit_events SET actor_id = NULL WHERE actor_id = $1`,
		`UPDATE competition_results SET published_by = NULL WHERE published_by = $1`,
		`UPDATE competition_entrants SET created_by = NULL WHERE created_by = $1`,
		`UPDATE competition_entrants SET status_changed_by = NULL WHERE status_changed_by = $1`,
		`UPDATE competition_submissions SET recorded_by = NULL WHERE recorded_by = $1`,
		`UPDATE competition_submissions SET revoked_by = NULL WHERE revoked_by = $1`,
		`UPDATE competition_imports SET recorded_by = NULL WHERE recorded_by = $1`,
		`UPDATE competition_imports SET revoked_by = NULL WHERE revoked_by = $1`,
		`UPDATE competition_adjustments SET recorded_by = NULL WHERE recorded_by = $1`,
		`UPDATE competition_adjustments SET revoked_by = NULL WHERE revoked_by = $1`,
		`UPDATE competition_advancements SET recorded_by = NULL WHERE recorded_by = $1`,
		`UPDATE competition_advancements SET revoked_by = NULL WHERE revoked_by = $1`,
		// Their assignments as a Competition's staff go; one they made or
		// took back forgets who did (docs/competitions.md "Staff").
		`DELETE FROM competition_staff WHERE user_id = $1`,
		`UPDATE competition_staff SET granted_by = NULL WHERE granted_by = $1`,
		`UPDATE competition_staff SET revoked_by = NULL WHERE revoked_by = $1`,
		// What was handed in for a Stage forgets who handed it in and who
		// judged it, and the Stage's settings who wrote them
		// (docs/competition-submissions.md).
		`UPDATE competition_submission_versions SET submitted_by = NULL WHERE submitted_by = $1`,
		`UPDATE competition_submission_versions SET status_by = NULL WHERE status_by = $1`,
		`UPDATE competition_submission_settings SET updated_by = NULL WHERE updated_by = $1`,
		// A judge's row forgets them, and stops judging; their scores stay
		// (docs/competition-judging.md).
		`UPDATE competition_judges SET user_id = NULL, revoked_at = COALESCE(revoked_at, now()) WHERE user_id = $1`,
		`UPDATE competition_judges SET assigned_by = NULL WHERE assigned_by = $1`,
		`UPDATE competition_judges SET revoked_by = NULL WHERE revoked_by = $1`,
		`UPDATE competition_judges SET scores_excluded_by = NULL WHERE scores_excluded_by = $1`,
		// Team membership mails not sent yet: none goes to the person, and
		// none names them as the one who made the change.
		`DELETE FROM team_membership_mails WHERE subject_id = $1`,
		`UPDATE team_membership_mails SET actor_id = NULL WHERE actor_id = $1`,
		// Privilege notices not sent yet: none goes to the person, and none
		// names them as the one changed or the one who made the change.
		`DELETE FROM privilege_notice_mails WHERE recipient_id = $1`,
		`DELETE FROM mail_outbox WHERE kind = 'guest_items_linked' AND ref_id = $1`,
		`UPDATE privilege_notice_mails SET subject_id = NULL WHERE subject_id = $1`,
		`UPDATE privilege_notice_mails SET actor_id = NULL WHERE actor_id = $1`,
		// Access reviews (docs/access-reviews.md): what was asked about the
		// person goes; an answer they gave to someone else's item stays
		// without them, as does a review they started. The review's row
		// before its items and those by id, as accessreview.PostgresStore
		// locks them.
		`UPDATE access_reviews SET created_by = NULL WHERE created_by = $1`,
		`SELECT id FROM access_review_items WHERE user_id = $1 OR decided_by = $1 ORDER BY id FOR UPDATE`,
		`DELETE FROM access_review_items WHERE user_id = $1`,
		`UPDATE access_review_items SET decided_by = NULL WHERE decided_by = $1`,
		`DELETE FROM access_review_mails WHERE recipient_id = $1`,
		// Management membership terms (docs/management-membership-terms.md):
		// the person's terms and the mails that go to them or name them go;
		// a term they granted forgets who granted it.
		`DELETE FROM management_term_mails WHERE recipient_id = $1 OR subject_id = $1`,
		`DELETE FROM management_membership_terms WHERE user_id = $1`,
		`UPDATE management_membership_terms SET granted_by = NULL WHERE granted_by = $1`,
		// The team page notice's ledger (docs/team-page-consent.md).
		`DELETE FROM team_page_notices WHERE user_id = $1`,
		// The team workspace (docs/team-workspace.md, ADR 0096):
		// the person's absence notices and wrong code records go; their
		// attendance rows stay as counts without them, and every record
		// forgets them as the one who wrote it ("Silinmiş kullanıcı").
		`DELETE FROM team_absence_notices WHERE user_id = $1`,
		`DELETE FROM team_checkin_failures WHERE user_id = $1`,
		`UPDATE team_meeting_attendance SET user_id = NULL WHERE user_id = $1`,
		`UPDATE team_meeting_attendance SET marked_by = NULL WHERE marked_by = $1`,
		`UPDATE team_meeting_attendance_changes SET user_id = NULL WHERE user_id = $1`,
		`UPDATE team_meeting_attendance_changes SET changed_by = NULL WHERE changed_by = $1`,
		`UPDATE team_meeting_series SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_meeting_series SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_meeting_series SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE team_meetings SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_meetings SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_meetings SET cancelled_by = NULL WHERE cancelled_by = $1`,
		`UPDATE team_meetings SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE team_meetings SET opened_by = NULL WHERE opened_by = $1`,
		`UPDATE team_meetings SET closed_by = NULL WHERE closed_by = $1`,
		`UPDATE team_meeting_minutes SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_meeting_minutes SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_meeting_minutes SET published_by = NULL WHERE published_by = $1`,
		`UPDATE team_meeting_minutes SET corrected_by = NULL WHERE corrected_by = $1`,
		`UPDATE team_meeting_minutes SET chair_id = NULL WHERE chair_id = $1`,
		`DELETE FROM team_action_item_requests WHERE user_id = $1`,
		// Team tasks (docs/team-workspace.md "Tasks"): the person's
		// submissions (their files' links with them: the Media are
		// detached, and their uploads purged by erase_profile_media), the
		// conversations under their assignments and every entry they wrote
		// go, as their naming in a task; their assignments stay as counts
		// without them, and every record forgets them as its writer.
		`DELETE FROM team_task_submissions WHERE assignment_id IN (SELECT id FROM team_task_assignments WHERE user_id = $1)`,
		`DELETE FROM team_task_comments WHERE assignment_id IN (SELECT id FROM team_task_assignments WHERE user_id = $1)`,
		`DELETE FROM team_task_comments WHERE author_id = $1`,
		`DELETE FROM team_task_people WHERE user_id = $1`,
		`UPDATE team_task_assignments SET user_id = NULL WHERE user_id = $1`,
		`UPDATE team_task_assignments SET reviewed_by = NULL WHERE reviewed_by = $1`,
		`UPDATE team_task_assignments SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_tasks SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_tasks SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_tasks SET archived_by = NULL WHERE archived_by = $1`,
		// Team polls (docs/team-workspace.md "Polls"): the person's votes
		// go, and with them their part in an open poll's counts; a closed
		// poll keeps its totals. Options and polls forget who wrote them.
		`DELETE FROM team_poll_votes WHERE user_id = $1`,
		`UPDATE team_poll_options SET proposed_by = NULL WHERE proposed_by = $1`,
		`UPDATE team_poll_options SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE team_polls SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_polls SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_polls SET closed_by = NULL WHERE closed_by = $1`,
		`UPDATE team_polls SET archived_by = NULL WHERE archived_by = $1`,
		// The learning path and the resource library (docs/team-workspace.md
		// "Learning", "Resources"): what the person completed goes; the
		// courses, modules and resources, files too, are the Team's and
		// stay, without who wrote or added them.
		`DELETE FROM team_module_progress WHERE user_id = $1`,
		`UPDATE team_courses SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_courses SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_courses SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE team_course_modules SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_course_modules SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_course_modules SET archived_by = NULL WHERE archived_by = $1`,
		`UPDATE team_resources SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_resources SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_resources SET archived_by = NULL WHERE archived_by = $1`,
		// A Team's status updates stay, without who wrote them.
		`UPDATE team_status_updates SET written_by = NULL WHERE written_by = $1`,
		// A Team's notices too: they are the Team's.
		`UPDATE team_notices SET created_by = NULL WHERE created_by = $1`,
		`UPDATE team_notices SET updated_by = NULL WHERE updated_by = $1`,
		`UPDATE team_notices SET archived_by = NULL WHERE archived_by = $1`,
		// A News e-mail forgets who approved and who asked for it
		// (docs/news-workflow.md "E-mail"); one not sent yet still goes.
		`UPDATE news_mail_outbox SET approved_by = NULL WHERE approved_by = $1`,
		`UPDATE news_mail_outbox SET requested_by = NULL WHERE requested_by = $1`,
		// Remove a person's reports, including their device details and
		// replies. Other people's reports forget who answered them.
		`DELETE FROM problem_reports WHERE reporter_id = $1`,
		`UPDATE problem_reports SET answered_by = NULL WHERE answered_by = $1`,
		// A team notice still being sent forgets the leader.
		`UPDATE problem_report_team_notices SET recipients = array_remove(recipients, $1) WHERE recipients @> ARRAY[$1]::uuid[]`,
		// Security notices not sent yet, and the addresses they are found by
		// (docs/account-security-notices.md).
		`DELETE FROM account_security_notices WHERE user_id = $1`,
		`DELETE FROM account_security_addresses WHERE user_id = $1`,
		// Team invitations (docs/team-invitations.md): those the person sent
		// and that still wait end, their addresses with them; every
		// invitation forgets them as its inviter and as the one who joined.
		`UPDATE team_invitations SET status = 'void', finished_at = now(), email = NULL, decline_digests = '{}',
			mail_queued_at = NULL, mail_next_attempt_at = NULL, mail_claimed_at = NULL
		WHERE inviter_id = $1 AND status = 'pending'`,
		`UPDATE team_invitations SET inviter_id = NULL WHERE inviter_id = $1`,
		`UPDATE team_invitations SET accepted_user_id = NULL WHERE accepted_user_id = $1`,
		// Access requests (docs/access-requests.md): the person's own go,
		// with their mails; those they decided forget them, and no mail to
		// them stays. Their turn goes before their mails, the order the
		// worker holds them in.
		`DELETE FROM access_request_approvers WHERE recipient_id = $1`,
		`DELETE FROM access_requests WHERE requester_id = $1`,
		`UPDATE access_requests SET decided_by = NULL WHERE decided_by = $1`,
		`DELETE FROM access_request_mails WHERE recipient_id = $1`,
		`UPDATE access_request_mails SET found = array_remove(found, $1) WHERE $1 = ANY (found)`,
	}
	if err := clearTeamStatusNotes(ctx, tx, id, addresses); err != nil {
		return err
	}
	// The club memberships keep the payment, without the person
	// (docs/club-membership.md "Account erasure").
	memberships, _, err := eraseClubMemberships(ctx, tx, []uuid.UUID{id}, normalizedAddresses(addresses), at)
	if err != nil {
		return err
	}
	counts[ClubMembershipsErasedCount] = memberships
	// Before the News e-mails: a transition holds the News, then its rows.
	if err := eraseNews(ctx, tx, id, counts); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement, id); err != nil {
			return err
		}
	}
	if err := clearTeamTexts(ctx, tx, id, addresses, at, counts); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE users SET
			email = '', first_name = '', last_name = '', username = '', school_email = '', sky_number = '',
			student_card_uid = NULL, linkedin = '', university = '', faculty = '', department = '', ytu_linked = false, phone = '',
			profile_picture_id = NULL, profile_picture_url = '', account_state = 'anonymized',
			anonymized_at = COALESCE(anonymized_at, $2), updated_at = $2
		WHERE id = $1 AND account_state = 'deletion_pending'
	`, id, at); err != nil {
		return err
	}
	if profileMediaID != nil {
		// Shared: anything but the person's own profile uses it, a Media
		// attachment of another product included.
		var shared bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM media_attachments
				WHERE media_id = $1
				  AND NOT (owner_service = 'core' AND owner_type = 'user' AND role = 'profile_picture' AND owner_id = $2::text)
			UNION ALL SELECT 1 FROM events WHERE cover_image_id = $1
			UNION ALL SELECT 1 FROM event_images WHERE media_id = $1
			UNION ALL SELECT 1 FROM users WHERE profile_picture_id = $1
			UNION ALL SELECT 1 FROM certificate_templates
				WHERE draft_layout->>'backgroundMediaId' = $1::text
				   OR EXISTS (SELECT 1 FROM jsonb_array_elements(COALESCE(draft_layout->'elements', '[]'::jsonb)) element WHERE element->>'mediaId' = $1::text)
			UNION ALL SELECT 1 FROM certificate_template_versions
				WHERE layout->>'backgroundMediaId' = $1::text
				   OR asset_manifest ? $1::text
				   OR EXISTS (SELECT 1 FROM jsonb_array_elements(COALESCE(layout->'elements', '[]'::jsonb)) element WHERE element->>'mediaId' = $1::text)
		)`, *profileMediaID, id).Scan(&shared); err != nil {
			return err
		}
		// A shared picture is not the profile erasure's (profile_media_id
		// stays empty): it goes with the recorded uploads, as club content.
		if shared {
			if err := media.RecordSharedProfilePicture(ctx, tx, id, *profileMediaID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE account_deletion_requests
			SET profile_media_id = CASE WHEN $3 THEN NULL ELSE COALESCE(profile_media_id, $2) END,
				updated_at = $4
			WHERE subject_id = $1
		`, id, profileMediaID, shared, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE media
			SET file_name = '', uploaded_by = NULL, deleted_by = NULL,
				deleted_at = CASE WHEN $3 THEN deleted_at ELSE COALESCE(deleted_at, $2) END,
				updated_at = $2
			WHERE id = $1
		`, *profileMediaID, at, shared); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `
		UPDATE account_deletion_requests SET profile_media_id = NULL, updated_at = $2 WHERE subject_id = $1
	`, id, at); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// clearGuestData clears the guest data keyed by the person's addresses (spec
// §3.4). Only rows without an owner are guest data: a guest ticket keeps its
// check-ins and an ownerless certificate its recipient name, serial and PDF,
// the rule owned certificates already follow.
func clearGuestData(ctx context.Context, tx pgx.Tx, addresses []string, at time.Time) error {
	emails := normalizedAddresses(addresses)
	if len(emails) == 0 {
		return nil
	}
	// The guest Tickets' feedback invites and unsent Notifications go with
	// their identity.
	for _, table := range []string{"feedback_invites", "ticket_notifications"} {
		if _, err := tx.Exec(ctx, `
			DELETE FROM `+table+` WHERE ticket_id IN (
				SELECT id FROM tickets WHERE owner_id IS NULL AND guest_email <> '' AND lower(btrim(guest_email)) = ANY($1))
		`, emails); err != nil {
			return err
		}
	}
	// A raffle keeps the guest Tickets' places (ids, docs/raffle.md); a
	// forfeit's reason may name the guest, so it goes before the Tickets
	// lose their address.
	if _, err := tx.Exec(ctx, `
		UPDATE event_raffle_entries SET forfeit_reason = NULL
		WHERE forfeit_reason IS NOT NULL AND ticket_id IN (
			SELECT id FROM tickets WHERE owner_id IS NULL AND guest_email <> '' AND lower(btrim(guest_email)) = ANY($1))
	`, emails); err != nil {
		return err
	}
	// A guest's place on a waiting list goes with the guest, as a
	// member's (eraseAccount).
	if _, err := tx.Exec(ctx, `
		UPDATE tickets SET status = 'cancelled', status_changed_at = $2, waitlisted_at = NULL,
			cancelled_at = $2, cancelled_by = 'holder', updated_at = $2
		WHERE owner_id IS NULL AND status = 'waitlisted' AND guest_email <> '' AND lower(btrim(guest_email)) = ANY($1)
	`, emails, at); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tickets
		SET guest_first_name = '', guest_last_name = '', guest_email = '', guest_phone_number = '', updated_at = $2,
			guest_university = '', guest_department = '', guest_grade = '',
			access_key = NULL, qr_version = qr_version + 1, cancel_reason = NULL, form_response_id = NULL
		WHERE owner_id IS NULL AND guest_email <> '' AND lower(btrim(guest_email)) = ANY($1)
	`, emails, at); err != nil {
		return err
	}
	// Team invitations waiting for one of the addresses end, as declined so
	// that whoever sent them does not learn of the erasure (one past its last
	// day has already read as expired), and the counts
	// kept of the addresses go (docs/team-invitations.md).
	if _, err := tx.Exec(ctx, `
		UPDATE team_invitations SET status = CASE WHEN expires_at < $2 THEN 'expired' ELSE 'declined' END, finished_at = $2, email = NULL, decline_digests = '{}',
			mail_queued_at = NULL, mail_next_attempt_at = NULL, mail_claimed_at = NULL
		WHERE status = 'pending' AND email = ANY($1)
	`, emails, at); err != nil {
		return err
	}
	digests := make([][]byte, 0, len(emails))
	for _, address := range emails {
		digests = append(digests, InvitationCountDigest(address))
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM team_invitation_address_counts WHERE email_sha256 = ANY($1::bytea[])
	`, digests); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE certificates
		SET recipient_email = ''
		WHERE owner_id IS NULL AND recipient_email <> '' AND lower(btrim(recipient_email)) = ANY($1)
	`, emails)
	return err
}

// HardPurgeAccount is intentionally not exposed through Store or an HTTP service.
// It exists only for controlled retention maintenance after anonymization.
func (s *PostgresStore) HardPurgeAccount(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM users
		WHERE id = $1 AND account_state = 'anonymized'
		  AND EXISTS (
			SELECT 1 FROM account_deletion_requests
			WHERE subject_id = $1 AND status = 'completed'
		  )
	`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// InvitationCountDigest is what team_invitation_address_counts keeps of a
// normalised address: the SHA-256 of it without a "+tag", since every tag of
// a mailbox reaches the same person. An erasure deletes by the same digest.
func InvitationCountDigest(address string) []byte {
	if at := strings.LastIndexByte(address, '@'); at > 0 {
		if tag := strings.IndexByte(address[:at], '+'); tag > 0 {
			address = address[:tag] + address[at:]
		}
	}
	digest := sha256.Sum256([]byte(address))
	return digest[:]
}

// normalizedAddresses are the addresses trimmed and in lower case, each
// once, the empty ones left out; never nil.
func normalizedAddresses(addresses []string) []string {
	emails := make([]string, 0, len(addresses))
	for _, address := range addresses {
		if address = strings.ToLower(strings.TrimSpace(address)); address != "" && !slices.Contains(emails, address) {
			emails = append(emails, address)
		}
	}
	return emails
}
