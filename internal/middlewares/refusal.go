package middlewares

import (
	"errors"

	"github.com/gofiber/fiber/v3"
)

// The problem codes a middleware refuses with (docs/problem-codes.md, "The
// caller"). A client tells a session to renew (token_missing, token_invalid)
// from one that no renewal brings back (account_blocked) by them.
const (
	CodeTokenMissing            = "token_missing"
	CodeTokenInvalid            = "token_invalid"
	CodeTokenSubjectUnknown     = "token_subject_unknown"
	CodeAccountBlocked          = "account_blocked"
	CodeAccountCheckUnavailable = "account_check_unavailable"
	CodeGroupsUnavailable       = "groups_unavailable"
)

// refusal is a middleware's fiber.Error with the problem code the error
// handler answers with it. It logs and compares as the error it holds.
type refusal struct {
	err  *fiber.Error
	code string
}

func (r *refusal) Error() string { return r.err.Error() }
func (r *refusal) Unwrap() error { return r.err }

func refuse(err *fiber.Error, code string) error { return &refusal{err: err, code: code} }

// CodeOf is the problem code err was refused with, "" without one.
func CodeOf(err error) string {
	var r *refusal
	if errors.As(err, &r) {
		return r.code
	}
	return ""
}
