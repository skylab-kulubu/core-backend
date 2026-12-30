package skypass

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

// ApplePass is a person's Apple Wallet pass that opens the door: a row of
// skypass_apple_wallet_passes. One that ended has no row, so its code,
// however well signed, names nothing.
type ApplePass struct {
	PassID    string
	UserID    uuid.UUID
	CreatedAt time.Time
}

// AppleWalletStore keeps the passes, at most one a person.
type AppleWalletStore interface {
	PassOf(ctx context.Context, userID uuid.UUID) (ApplePass, bool, error)
	// CreatePass adds a pass, or returns the person's when there is one
	// already. A person who is not active gets ErrNotFound.
	CreatePass(ctx context.Context, userID uuid.UUID, passID string, at time.Time) (ApplePass, error)
	PassByID(ctx context.Context, passID string) (ApplePass, bool, error)
	// DeleteOf ends the person's pass and reports how many it ended.
	DeleteOf(ctx context.Context, userID uuid.UUID) (int64, error)
}

// MemoryAppleWalletStore is an AppleWalletStore in memory, for tests.
type MemoryAppleWalletStore struct {
	mu     sync.Mutex
	passes map[uuid.UUID]ApplePass
}

func NewMemoryAppleWalletStore() *MemoryAppleWalletStore {
	return &MemoryAppleWalletStore{passes: map[uuid.UUID]ApplePass{}}
}

func (s *MemoryAppleWalletStore) PassOf(_ context.Context, userID uuid.UUID) (ApplePass, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.passes[userID]
	return p, ok, nil
}

func (s *MemoryAppleWalletStore) CreatePass(_ context.Context, userID uuid.UUID, passID string, at time.Time) (ApplePass, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.passes[userID]; ok {
		return p, nil
	}
	p := ApplePass{PassID: passID, UserID: userID, CreatedAt: at}
	s.passes[userID] = p
	return p, nil
}

func (s *MemoryAppleWalletStore) PassByID(_ context.Context, passID string) (ApplePass, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.passes {
		if p.PassID == passID {
			return p, true, nil
		}
	}
	return ApplePass{}, false, nil
}

func (s *MemoryAppleWalletStore) DeleteOf(_ context.Context, userID uuid.UUID) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.passes[userID]; !ok {
		return 0, nil
	}
	delete(s.passes, userID)
	return 1, nil
}

// PostgresAppleWalletStore keeps the passes in skypass_apple_wallet_passes.
type PostgresAppleWalletStore struct {
	pool *pgxpool.Pool
}

func NewPostgresAppleWalletStore(pool *pgxpool.Pool) *PostgresAppleWalletStore {
	return &PostgresAppleWalletStore{pool: pool}
}

// one reads a row, or false when there is none.
func (s *PostgresAppleWalletStore) one(ctx context.Context, sql string, args ...any) (ApplePass, bool, error) {
	var p ApplePass
	err := s.pool.QueryRow(ctx, sql, args...).Scan(&p.PassID, &p.UserID, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApplePass{}, false, nil
	}
	return p, err == nil, err
}

func (s *PostgresAppleWalletStore) PassOf(ctx context.Context, userID uuid.UUID) (ApplePass, bool, error) {
	return s.one(ctx, `SELECT pass_id, user_id, created_at FROM skypass_apple_wallet_passes WHERE user_id = $1`, userID)
}

func (s *PostgresAppleWalletStore) CreatePass(ctx context.Context, userID uuid.UUID, passID string, at time.Time) (ApplePass, error) {
	p, created, err := s.one(ctx, `
		INSERT INTO skypass_apple_wallet_passes (pass_id, user_id, created_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_id) DO NOTHING
		RETURNING pass_id, user_id, created_at`, passID, userID, at)
	if subjectlock.IsInactiveAccountReference(err) {
		return ApplePass{}, ErrNotFound
	}
	if err != nil || created {
		return p, err
	}
	// Another request made the person's pass first.
	p, ok, err := s.PassOf(ctx, userID)
	if err == nil && !ok {
		err = ErrConflict
	}
	return p, err
}

func (s *PostgresAppleWalletStore) PassByID(ctx context.Context, passID string) (ApplePass, bool, error) {
	return s.one(ctx, `SELECT pass_id, user_id, created_at FROM skypass_apple_wallet_passes WHERE pass_id = $1`, passID)
}

func (s *PostgresAppleWalletStore) DeleteOf(ctx context.Context, userID uuid.UUID) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM skypass_apple_wallet_passes WHERE user_id = $1`, userID)
	return tag.RowsAffected(), err
}
