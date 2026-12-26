// Package membership keeps the yearly club membership
// (docs/club-membership.md): a year's days, fee and payment note, on its
// Season, and one record per payment the club took, entered by hand.
//
// A person is a Year member on a day when that day is one of the year's and a
// record of theirs in that year is not cancelled. The year has its own two
// days: the Season's active mark moves at the handover and its end date ends
// the management terms, so neither is read here.
package membership

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

const (
	// MaxNote is a payment note's length, MaxName a name's, in characters.
	MaxNote = 300
	MaxName = 200
	// RecordsPerDay is how many payments one person may record in 24 hours.
	RecordsPerDay = 300
	maxRequestKey = 128
)

// The refusals' problem codes (docs/club-membership.md "Refusals").
const (
	CodeExists              = "membership_exists"
	CodeYearNotStarted      = "membership_year_not_started"
	CodeReceivedOutsideYear = "membership_received_outside_year"
	CodeYearNotSet          = "membership_year_not_set"
	CodeYearClosed          = "membership_year_closed"
	CodeYearHasPayments     = "membership_year_has_payments"
	CodeYearOverlap         = "membership_year_overlap"
	CodeAlreadyCancelled    = "membership_already_cancelled"
	CodeAddressRefused      = "membership_address_refused"
	CodeRecordLimit         = "membership_record_limit"
	CodeNotUnlinked         = "membership_not_unlinked"
	CodeMailLimit           = "membership_mail_limit"
	CodeMailTooSoon         = "membership_mail_too_soon"
	CodeKeyTooLong          = "request_key_too_long"
	CodeKeyReused           = "idempotency_conflict"
	CodeAddressHasAccount   = "membership_address_has_account"
	CodeUnavailable         = "membership_unavailable"

	CodeRenewalNoYear         = "membership_renewal_no_year"
	CodeRenewalNoPreviousYear = "membership_renewal_no_previous_year"
	CodeRenewalNoRecipients   = "membership_renewal_no_recipients"
	CodeRenewalAlreadySent    = "membership_renewal_already_sent"
	// CodeInvalid is an InvalidError's.
	CodeInvalid = "membership_invalid"
)

var (
	// ErrNotFound: no such record, or no such Season that is not archived.
	ErrNotFound = errors.New("membership: not found")
	// ErrForbidden: the caller may not, or the account that writes is not
	// active.
	ErrForbidden = errors.New("membership: forbidden")
	// ErrUnavailable: whose an address is could not be read; nothing was
	// written.
	ErrUnavailable = errors.New("membership: the accounts' addresses cannot be read")
)

// RefusalError is a refused write: the answer's status and code.
type RefusalError struct {
	Status int
	Code   string
}

func (e *RefusalError) Error() string { return "membership: " + e.Code }

func refusal(status int, code string) *RefusalError { return &RefusalError{Status: status, Code: code} }

var (
	ErrExists              = refusal(http.StatusConflict, CodeExists)
	ErrYearNotStarted      = refusal(http.StatusUnprocessableEntity, CodeYearNotStarted)
	ErrReceivedOutsideYear = refusal(http.StatusUnprocessableEntity, CodeReceivedOutsideYear)
	ErrYearNotSet          = refusal(http.StatusUnprocessableEntity, CodeYearNotSet)
	ErrYearClosed          = refusal(http.StatusConflict, CodeYearClosed)
	ErrYearHasPayments     = refusal(http.StatusConflict, CodeYearHasPayments)
	ErrYearOverlap         = refusal(http.StatusConflict, CodeYearOverlap)
	ErrAlreadyCancelled    = refusal(http.StatusConflict, CodeAlreadyCancelled)
	ErrAddressRefused      = refusal(http.StatusUnprocessableEntity, CodeAddressRefused)
	ErrRecordLimit         = refusal(http.StatusTooManyRequests, CodeRecordLimit)
	ErrNotUnlinked         = refusal(http.StatusConflict, CodeNotUnlinked)
	ErrMailLimit           = refusal(http.StatusConflict, CodeMailLimit)
	ErrMailTooSoon         = refusal(http.StatusTooManyRequests, CodeMailTooSoon)
	ErrKeyTooLong          = refusal(http.StatusBadRequest, CodeKeyTooLong)
	ErrKeyReused           = refusal(http.StatusConflict, CodeKeyReused)
	ErrAddressHasAccount   = refusal(http.StatusConflict, CodeAddressHasAccount)

	ErrRenewalNoYear         = refusal(http.StatusUnprocessableEntity, CodeRenewalNoYear)
	ErrRenewalNoPreviousYear = refusal(http.StatusUnprocessableEntity, CodeRenewalNoPreviousYear)
	ErrRenewalNoRecipients   = refusal(http.StatusUnprocessableEntity, CodeRenewalNoRecipients)
	ErrRenewalAlreadySent    = refusal(http.StatusConflict, CodeRenewalAlreadySent)
)

// ExistsError is ErrExists with the record the person already has that year.
type ExistsError struct{ Existing Membership }

func (e *ExistsError) Error() string { return ErrExists.Error() }
func (e *ExistsError) Unwrap() error { return ErrExists }

// AddressHasAccountError is ErrAddressHasAccount with the account: the
// payment is recorded on it, not on the address.
type AddressHasAccountError struct{ Account Actor }

func (e *AddressHasAccountError) Error() string { return ErrAddressHasAccount.Error() }
func (e *AddressHasAccountError) Unwrap() error { return ErrAddressHasAccount }

// InvalidError is a field that cannot be written as it was sent.
type InvalidError struct{ Field, Reason string }

func (e *InvalidError) Error() string { return "membership: invalid: " + e.Field + " " + e.Reason }

// An InvalidError's fields and reasons.
const (
	FieldPerson      = "person"
	FieldUserID      = "userId"
	FieldName        = "name"
	FieldEmail       = "email"
	FieldMethod      = "method"
	FieldReceivedBy  = "receivedBy"
	FieldReceivedOn  = "receivedOn"
	FieldStartsOn    = "startsOn"
	FieldEndsOn      = "endsOn"
	FieldFee         = "feeKurus"
	FieldPaymentNote = "paymentNote"

	ReasonRequired = "required"
	ReasonFormat   = "format"
	ReasonTooLong  = "too_long"
	ReasonRange    = "range"
	// ReasonASCII: an address with a letter outside ASCII. The accounts and
	// the mail providers of our people have none, so it is a slip of the
	// keyboard (ş for s) that would never reach the person.
	ReasonASCII = "ascii"
	// ReasonAccount: no active account of that id.
	ReasonAccount = "account"
)

// Method is how the money came.
type Method string

const (
	MethodCash     Method = "cash"
	MethodTransfer Method = "transfer"
)

// LinkSource is how a record came to its account.
type LinkSource string

const (
	// LinkWrite: recorded on the account.
	LinkWrite LinkSource = "write"
	// LinkSync: recorded with an address the account proved later.
	LinkSync LinkSource = "sync"
)

// YearState is a year's place around a day.
type YearState string

const (
	YearUpcoming YearState = "upcoming"
	YearCurrent  YearState = "current"
	YearPast     YearState = "past"
)

// Year is a Season's membership year.
type Year struct {
	SeasonID uuid.UUID
	// StartsOn and EndsOn are its first and last day; the last one counts to
	// its end.
	StartsOn, EndsOn Day
	FeeKurus         int
	// PaymentNote says how to pay; empty when there is none.
	PaymentNote string
	// UpdatedBy is nil once that account is erased.
	UpdatedBy *Actor
	UpdatedAt *time.Time
}

// Label is the year's name (Label).
func (y Year) Label() string { return Label(y.StartsOn, y.EndsOn) }

// StateOn is the year's state on a day.
func (y Year) StateOn(day Day) YearState {
	switch {
	case day < y.StartsOn:
		return YearUpcoming
	case day > y.EndsOn:
		return YearPast
	}
	return YearCurrent
}

// takes is the one rule of which year a payment goes to: the day the money
// was received is one of the year's and not after today. So nothing is
// recorded in a year that has not begun, and a past year still takes a
// payment received in it and entered late.
func (y Year) takes(receivedOn, today Day) error {
	switch {
	case today < y.StartsOn:
		return ErrYearNotStarted
	case receivedOn < y.StartsOn, receivedOn > y.EndsOn, receivedOn > today:
		return ErrReceivedOutsideYear
	}
	return nil
}

// YearSettings is what SetYear writes.
type YearSettings struct {
	StartsOn, EndsOn Day
	FeeKurus         int
	PaymentNote      string
}

// checked is the settings as they are kept.
func (s YearSettings) checked() (YearSettings, error) {
	for _, d := range []struct {
		field string
		day   Day
	}{{FieldStartsOn, s.StartsOn}, {FieldEndsOn, s.EndsOn}} {
		if d.day == "" {
			return s, &InvalidError{Field: d.field, Reason: ReasonRequired}
		}
		if got, ok := ParseDay(string(d.day)); !ok || got != d.day {
			return s, &InvalidError{Field: d.field, Reason: ReasonFormat}
		}
	}
	if s.EndsOn < s.StartsOn {
		return s, &InvalidError{Field: FieldEndsOn, Reason: ReasonRange}
	}
	if s.FeeKurus <= 0 || s.FeeKurus > math.MaxInt32 {
		return s, &InvalidError{Field: FieldFee, Reason: ReasonRange}
	}
	s.PaymentNote = strings.TrimSpace(s.PaymentNote)
	if utf8.RuneCountInString(s.PaymentNote) > MaxNote {
		return s, &InvalidError{Field: FieldPaymentNote, Reason: ReasonTooLong}
	}
	if !plainText(s.PaymentNote, "\r\n\t") {
		return s, &InvalidError{Field: FieldPaymentNote, Reason: ReasonFormat}
	}
	return s, nil
}

// State is what a record is now.
type State string

const (
	// StateActive: the member has an account.
	StateActive State = "active"
	// StateUnlinked: a Year member without an account yet.
	StateUnlinked State = "unlinked"
	// StateDuplicate: unlinked, and the account its address belongs to has
	// another record that stands this year.
	StateDuplicate State = "duplicate"
	// StateCancelled: entered by mistake.
	StateCancelled State = "cancelled"
	// StateErased: the member's account is erased; the payment stays.
	StateErased State = "erased"
)

// Actor is an account that took a payment, recorded or cancelled one.
type Actor struct {
	ID   uuid.UUID
	Name string
}

// Membership is one record: a payment and the person it was for.
type Membership struct {
	ID       uuid.UUID
	SeasonID uuid.UUID
	State    State
	// UserID is nil until an account is linked, and once it is erased. Name
	// and Email are the account's, or what was entered; empty once they are
	// gone.
	UserID *uuid.UUID
	Name   string
	Email  string
	// AmountKurus is the year's fee when it was recorded.
	AmountKurus int
	Method      Method
	// ReceivedBy, RecordedBy and CancelledBy are nil once those accounts are
	// erased.
	ReceivedBy  *Actor
	ReceivedOn  Day
	RecordedBy  *Actor
	RecordedAt  time.Time
	CancelledAt *time.Time
	CancelledBy *Actor
	LinkedAt    *time.Time
	LinkSource  LinkSource
	// DuplicateOf is the standing record of StateDuplicate.
	DuplicateOf *uuid.UUID
	// MailSends is how many mails that the record was made were asked for,
	// MailLastAt when the last one was.
	MailSends  int
	MailLastAt *time.Time
	ErasedAt   *time.Time
}

// Entry is a payment to record. The amount is not part of it: it is the
// year's fee.
type Entry struct {
	SeasonID uuid.UUID
	// UserID is the member's account; without one, Name and Email.
	UserID      uuid.UUID
	Name, Email string
	Method      Method
	// ReceivedBy is who took the money; uuid.Nil: who records it.
	ReceivedBy uuid.UUID
	// ReceivedOn is the day they took it; "": today.
	ReceivedOn Day
	RecordedBy uuid.UUID
	// RequestKey is the client's Idempotency-Key; "": none.
	RequestKey string
}

// checked is the entry as it is kept.
func (e Entry) checked() (Entry, error) {
	if e.UserID != uuid.Nil {
		if e.Name != "" || e.Email != "" {
			return e, &InvalidError{Field: FieldPerson, Reason: ReasonFormat}
		}
	} else {
		e.Name = strings.Join(strings.Fields(e.Name), " ")
		typed := strings.TrimSpace(e.Email)
		e.Email = identity.NormalizeAddress(e.Email)
		switch {
		case e.Name == "" && e.Email == "":
			return e, &InvalidError{Field: FieldPerson, Reason: ReasonRequired}
		case e.Name == "":
			return e, &InvalidError{Field: FieldName, Reason: ReasonRequired}
		case utf8.RuneCountInString(e.Name) > MaxName:
			return e, &InvalidError{Field: FieldName, Reason: ReasonTooLong}
		case !plainText(e.Name, ""):
			return e, &InvalidError{Field: FieldName, Reason: ReasonFormat}
		case e.Email == "":
			return e, &InvalidError{Field: FieldEmail, Reason: ReasonRequired}
		case strings.ContainsFunc(typed, func(r rune) bool { return r > unicode.MaxASCII }):
			// As typed: lower-casing makes an i of the dotted capital.
			return e, &InvalidError{Field: FieldEmail, Reason: ReasonASCII}
		case !identity.ValidAddress(e.Email):
			return e, &InvalidError{Field: FieldEmail, Reason: ReasonFormat}
		case identity.IsClubDomain(e.Email):
			// The club's own addresses are aliases of one shared box.
			return e, ErrAddressRefused
		}
	}
	switch e.Method {
	case MethodCash, MethodTransfer:
	case "":
		return e, &InvalidError{Field: FieldMethod, Reason: ReasonRequired}
	default:
		return e, &InvalidError{Field: FieldMethod, Reason: ReasonFormat}
	}
	if e.ReceivedOn != "" {
		if got, ok := ParseDay(string(e.ReceivedOn)); !ok || got != e.ReceivedOn {
			return e, &InvalidError{Field: FieldReceivedOn, Reason: ReasonFormat}
		}
	}
	if e.ReceivedBy == uuid.Nil {
		e.ReceivedBy = e.RecordedBy
	}
	if e.RequestKey = strings.TrimSpace(e.RequestKey); len(e.RequestKey) > maxRequestKey {
		return e, ErrKeyTooLong
	}
	return e, nil
}

// requestHash is what is kept of the Idempotency-Key: its SHA-256, "" for
// none.
func (e Entry) requestHash() string {
	if e.RequestKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(e.RequestKey))
	return hex.EncodeToString(sum[:])
}

// repeats reports whether m is what e recorded before. What m no longer
// holds is not compared: a name and address go once an account is linked, a
// person once they are erased. Nor is a day the caller left out.
func (e Entry) repeats(m Membership) bool {
	if e.SeasonID != m.SeasonID || e.Method != m.Method {
		return false
	}
	if e.ReceivedOn != "" && e.ReceivedOn != m.ReceivedOn {
		return false
	}
	if m.ReceivedBy != nil && m.ReceivedBy.ID != e.ReceivedBy {
		return false
	}
	switch {
	case m.UserID == nil && m.Email == "":
		return true
	case m.UserID == nil:
		return e.UserID == uuid.Nil && e.Email == m.Email && e.Name == m.Name
	case m.LinkSource == LinkSync:
		return e.UserID == uuid.Nil
	}
	return e.UserID == *m.UserID
}

// plainText reports whether s is text with no control character but those of
// allowed.
func plainText(s, allowed string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && !strings.ContainsRune(allowed, r)
	})
}
