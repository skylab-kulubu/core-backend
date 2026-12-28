package attendancedisplay

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seenEvery is how fine last_seen_at is: a screen asks every 15 seconds and
// the row is written once a minute.
const seenEvery = time.Minute

// Store keeps the links.
type Store interface {
	// Insert writes d with its key's digest and answers it with its
	// creation time.
	Insert(ctx context.Context, d Display, digest []byte) (Display, error)
	// List is the Event's links, latest first.
	List(ctx context.Context, eventID uuid.UUID) ([]Display, error)
	// ByKey is the link whose key has that digest, or ErrNotFound.
	ByKey(ctx context.Context, digest []byte) (Display, error)
	// Revoke revokes the Event's link id, ErrNotFound for none. One already
	// revoked keeps its first revocation.
	Revoke(ctx context.Context, eventID, id uuid.UUID, by *uuid.UUID) error
	// Seen notes that the link's screen asked at now, once a minute.
	Seen(ctx context.Context, id uuid.UUID, now time.Time) error
}

// PostgresStore is the Store on core's database.
type PostgresStore struct{ pool *pgxpool.Pool }

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

const cols = `id, event_id, session_id, label, ttl_seconds, created_by, created_at, last_seen_at, revoked_at`

func scan(row pgx.Row) (Display, error) {
	var d Display
	var ttl int
	err := row.Scan(&d.ID, &d.EventID, &d.SessionID, &d.Label, &ttl, &d.CreatedBy, &d.CreatedAt, &d.LastSeenAt, &d.RevokedAt)
	d.TTL = time.Duration(ttl) * time.Second
	return d, err
}

func (s *PostgresStore) Insert(ctx context.Context, d Display, digest []byte) (Display, error) {
	return scan(s.pool.QueryRow(ctx, `
		INSERT INTO attendance_displays (id, event_id, session_id, label, ttl_seconds, key_hash, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING `+cols, d.ID, d.EventID, d.SessionID, d.Label, int(d.TTL/time.Second), digest, d.CreatedBy))
}

func (s *PostgresStore) List(ctx context.Context, eventID uuid.UUID) ([]Display, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+cols+` FROM attendance_displays
		WHERE event_id = $1 ORDER BY created_at DESC, id DESC`, eventID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Display, error) { return scan(row) })
}

func (s *PostgresStore) ByKey(ctx context.Context, digest []byte) (Display, error) {
	d, err := scan(s.pool.QueryRow(ctx, `SELECT `+cols+` FROM attendance_displays WHERE key_hash = $1`, digest))
	if errors.Is(err, pgx.ErrNoRows) {
		return Display{}, ErrNotFound
	}
	return d, err
}

func (s *PostgresStore) Revoke(ctx context.Context, eventID, id uuid.UUID, by *uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE attendance_displays
		SET revoked_by = CASE WHEN revoked_at IS NULL THEN $3 ELSE revoked_by END, revoked_at = COALESCE(revoked_at, now())
		WHERE id = $2 AND event_id = $1`, eventID, id, by)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *PostgresStore) Seen(ctx context.Context, id uuid.UUID, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE attendance_displays SET last_seen_at = $2
		WHERE id = $1 AND (last_seen_at IS NULL OR last_seen_at <= $3)`, id, now, now.Add(-seenEvery))
	return err
}

// MemoryStore is the Store for tests.
type MemoryStore struct {
	mu   sync.Mutex
	rows []Display
	keys map[string]uuid.UUID
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{keys: map[string]uuid.UUID{}} }

func (s *MemoryStore) at(id uuid.UUID) int {
	return slices.IndexFunc(s.rows, func(d Display) bool { return d.ID == id })
}

func (s *MemoryStore) Insert(_ context.Context, d Display, digest []byte) (Display, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d.CreatedAt = time.Now().UTC()
	s.rows = append(s.rows, d)
	s.keys[hex.EncodeToString(digest)] = d.ID
	return d, nil
}

func (s *MemoryStore) List(_ context.Context, eventID uuid.UUID) ([]Display, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Display{}
	for _, d := range slices.Backward(s.rows) {
		if d.EventID == eventID {
			out = append(out, d)
		}
	}
	return out, nil
}

func (s *MemoryStore) ByKey(_ context.Context, digest []byte) (Display, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.keys[hex.EncodeToString(digest)]
	if !ok {
		return Display{}, ErrNotFound
	}
	return s.rows[s.at(id)], nil
}

func (s *MemoryStore) Revoke(_ context.Context, eventID, id uuid.UUID, _ *uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.at(id)
	if at < 0 || s.rows[at].EventID != eventID {
		return ErrNotFound
	}
	if s.rows[at].RevokedAt == nil {
		now := time.Now().UTC()
		s.rows[at].RevokedAt = &now
	}
	return nil
}

func (s *MemoryStore) Seen(_ context.Context, id uuid.UUID, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at := s.at(id); at >= 0 {
		if last := s.rows[at].LastSeenAt; last == nil || now.Sub(*last) >= seenEvery {
			s.rows[at].LastSeenAt = &now
		}
	}
	return nil
}
