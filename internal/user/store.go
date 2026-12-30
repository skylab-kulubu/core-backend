package user

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/ytu"
)

var (
	ErrNotFound                        = errors.New("user not found")
	ErrConflict                        = errors.New("user conflict")
	ErrSkyLimit                        = errors.New("sky number limit")
	ErrInvalid                         = errors.New("user invalid")
	ErrAccountBlocked                  = errors.New("user account blocked")
	ErrLeaseLost                       = errors.New("account deletion lease lost")
	ErrSelfDeletionIdempotencyConflict = errors.New("self deletion idempotency conflict")
	// ErrOperatorStepRefused is RecordOperatorErasureStep refusing: the
	// request is not in manual intervention under that service step's 404
	// code, or that step is checkpointed already.
	ErrOperatorStepRefused = errors.New("account deletion request does not wait on that service step")
	// ErrYTUManaged refuses an edit that would change the university,
	// faculty or department of a YTÜ-linked person: those follow the YTÜ
	// Microsoft login, which would overwrite the edit anyway.
	ErrYTUManaged = errors.New("user profile field follows the YTÜ login")
	// ErrSkyNumberContended is Ensure giving up on assigning a Sky number
	// while other people took every one it tried: contention that passes.
	// It is an ErrConflict.
	ErrSkyNumberContended = fmt.Errorf("%w: every Sky number tried was taken meanwhile", ErrConflict)
)

// InvalidError is an ErrInvalid that names the profile field to fix, as the
// API's body calls it.
type InvalidError struct{ Field string }

func (e *InvalidError) Error() string { return "user invalid: " + e.Field }
func (e *InvalidError) Unwrap() error { return ErrInvalid }

type Store interface {
	Get(ctx context.Context, id uuid.UUID) (User, error)
	Upsert(ctx context.Context, u User) (User, bool, error)
	// UpdateProfile gives edit the row as stored and writes the editable
	// profile edit leaves in it, all under the row's lock: of two writes at
	// the same time the second edits what the first wrote. edit changes only
	// what it is given (no request, no other read of the store, since the
	// row is held meanwhile); its error ends the call with nothing written.
	// An account that is not active is refused before edit.
	//
	// For a YTÜ-linked person it keeps the stored university, faculty and
	// department whatever edit does; only SetYTUProfile writes those. It
	// never writes the card UID: only SetStudentCardUID and anonymization
	// do, so a profile write cannot bring a removed card back.
	UpdateProfile(ctx context.Context, id uuid.UUID, edit func(*User) error) (User, error)
	// SetYTUProfile stores what the YTÜ Microsoft login says and marks the
	// person YTÜ-linked. It refuses an account that is not active.
	SetYTUProfile(ctx context.Context, id uuid.UUID, p ytu.Profile) (User, error)
	// Search is the active rows with q in the e-mail, the names (the full
	// name included), the school e-mail, the Sky number or the username,
	// the Turkish letters folded (FoldName), by last name.
	Search(ctx context.Context, q string) ([]User, error)
	FindByEmail(ctx context.Context, email string) ([]User, error)
	FindByStudentCardUID(ctx context.Context, uid string) (User, error)
	SetStudentCardUID(ctx context.Context, id uuid.UUID, uid string) (User, error)
	NextSkyNumber(ctx context.Context) (string, error)
	RequestDeletion(ctx context.Context, id uuid.UUID, requestedBy *uuid.UUID) (DeletionRequest, error)
	// AnonymizeAccount erases core's personal data of the person. emails are
	// the addresses the person holds outside core's row; with the row's own
	// they select core's guest data to clear too.
	AnonymizeAccount(ctx context.Context, id uuid.UUID, at time.Time, emails []string) error
	// AttributionState is AttributionBlocked for a person with a deletion
	// marker, a row or not: user reads answer a hard-purged person (no row,
	// a marker) as deleted from it.
	AttributionState(ctx context.Context, id uuid.UUID) (AttributionState, error)
	// Accounts reads the people's rows and whether core may still show
	// them in one query, for a list of people (the public team list). A
	// person with neither a row nor a deletion marker is not in the map.
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Account, error)
	// ListDirectory is a page of the active rows, newest first (created_at
	// descending, then id), and how many active rows match in all: the
	// panel's user list (GET /v1/users/directory).
	ListDirectory(ctx context.Context, q DirectoryQuery) (DirectoryPage, error)
}

// DirectoryQuery is what ListDirectory reads: Search's folded part match
// on Query (empty matches everyone), narrowed by the filters.
type DirectoryQuery struct {
	Query string
	// NamesOnly matches Query against the e-mail and the names alone, as
	// the limited user read searches (no school e-mail, Sky number or
	// username).
	NamesOnly bool
	// NoSchoolEmail keeps the rows with no school e-mail.
	NoSchoolEmail bool
	// CreatedSince, when set, keeps the rows created at or after it.
	CreatedSince time.Time
	Offset       int
	Limit        int
}

// DirectoryPage is a ListDirectory answer: the page and the match count.
type DirectoryPage struct {
	Users []User
	Total int
}

// Account is a person as Store.Accounts reads them: the row core stores
// (User, when Stored), and Blocked for a person core may no longer show,
// whose account is not active or who has a deletion marker, a row or not
// (a hard-purged person).
type Account struct {
	User    User
	Stored  bool
	Blocked bool
}

type SkySync interface {
	ReadSkyNumber(ctx context.Context, id uuid.UUID) (string, error)
	WriteSkyNumber(ctx context.Context, id uuid.UUID, skyNumber string) error
}
