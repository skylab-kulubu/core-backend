package membership

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A year begins and ends with an Istanbul day, not a UTC one.
func TestADayIsIstanbuls(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]Day{
		"2027-08-31T20:59:59Z":      "2027-08-31",
		"2027-08-31T21:00:00Z":      "2027-09-01",
		"2027-08-31T23:59:59+03:00": "2027-08-31",
		"2027-09-01T00:00:00+03:00": "2027-09-01",
	} {
		moment, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		if got := DayOf(moment); got != want {
			t.Errorf("%s is %s, want %s", at, got, want)
		}
	}
	for raw, want := range map[string]Day{"2027-02-28": "2027-02-28", " 2028-02-29 ": "2028-02-29", "2027-02-29": "", "31.08.2027": "", "2027-8-31": "", "": ""} {
		if got, ok := ParseDay(raw); got != want || ok != (want != "") {
			t.Errorf("ParseDay(%q) = %q, %v", raw, got, ok)
		}
	}
}

// The year to set follows the last one, or is the one of today when nobody set
// any for longer.
func TestTheYearAfterIsNamed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		last, today Day
		want        string
	}{
		{"2027-08-31", "2027-08-01", "2027–2028"},
		{"2027-08-31", "2027-09-01", "2027–2028"},
		{"2027-08-31", "2028-08-31", "2027–2028"},
		{"2027-08-31", "2028-09-01", "2028–2029"},
		{"2026-12-31", "2027-01-05", "2027"},
		{"2028-02-28", "2028-02-29", "2028–2029"},
		{"", "2027-09-01", ""},
	} {
		if got := LabelAfter(c.last, c.today); got != c.want {
			t.Errorf("after %s, on %s: %q, want %q", c.last, c.today, got, c.want)
		}
	}
}

func TestAYearIsNamedByItsDays(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		first, last Day
		want        string
	}{{"2026-09-01", "2027-08-31", "2026–2027"}, {"2027-01-01", "2027-12-31", "2027"}, {"2027-05-05", "2027-05-05", "2027"}} {
		if got := (Year{StartsOn: c.first, EndsOn: c.last}).Label(); got != c.want {
			t.Errorf("%s to %s is %q, want %q", c.first, c.last, got, c.want)
		}
	}
}

// The one rule: the money was received on a day of the year and not after
// today, so a year that has not begun takes nothing.
func TestAYearTakesWhatWasReceivedInIt(t *testing.T) {
	t.Parallel()
	y := Year{StartsOn: "2026-09-01", EndsOn: "2027-08-31"}
	for _, c := range []struct {
		received, today Day
		want            error
	}{
		{"2026-08-31", "2026-08-31", ErrYearNotStarted},
		{"2026-09-01", "2026-08-31", ErrYearNotStarted},
		{"2026-09-01", "2026-09-01", nil},
		{"2026-08-31", "2026-09-01", ErrReceivedOutsideYear},
		{"2026-10-03", "2026-10-02", ErrReceivedOutsideYear},
		{"2026-10-02", "2026-10-02", nil},
		{"2027-08-31", "2027-08-31", nil},
		{"2027-08-30", "2027-09-02", nil},
		{"2027-08-31", "2029-01-01", nil},
		{"2027-09-01", "2027-09-02", ErrReceivedOutsideYear},
	} {
		if err := y.takes(c.received, c.today); !errors.Is(err, c.want) {
			t.Errorf("received %s, today %s: %v, want %v", c.received, c.today, err, c.want)
		}
	}
	for day, want := range map[Day]YearState{"2026-08-31": YearUpcoming, "2026-09-01": YearCurrent, "2027-08-31": YearCurrent, "2027-09-01": YearPast} {
		if got := y.StateOn(day); got != want {
			t.Errorf("on %s the year is %s, want %s", day, got, want)
		}
	}
}

func TestYearSettingsAreChecked(t *testing.T) {
	t.Parallel()
	good := YearSettings{StartsOn: "2026-09-01", EndsOn: "2027-08-31", FeeKurus: 2000, PaymentNote: "  Stanttan\nelden ya da havale \n"}
	kept, err := good.checked()
	if err != nil || kept.PaymentNote != "Stanttan\nelden ya da havale" {
		t.Fatalf("%+v, %v", kept, err)
	}
	for name, c := range map[string]struct {
		change func(*YearSettings)
		want   InvalidError
	}{
		"no first day":       {func(s *YearSettings) { s.StartsOn = "" }, InvalidError{FieldStartsOn, ReasonRequired}},
		"no last day":        {func(s *YearSettings) { s.EndsOn = "" }, InvalidError{FieldEndsOn, ReasonRequired}},
		"no such day":        {func(s *YearSettings) { s.EndsOn = "2027-02-29" }, InvalidError{FieldEndsOn, ReasonFormat}},
		"ends before it":     {func(s *YearSettings) { s.EndsOn = "2026-08-31" }, InvalidError{FieldEndsOn, ReasonRange}},
		"free":               {func(s *YearSettings) { s.FeeKurus = 0 }, InvalidError{FieldFee, ReasonRange}},
		"more than is kept":  {func(s *YearSettings) { s.FeeKurus = 1 << 31 }, InvalidError{FieldFee, ReasonRange}},
		"a long note":        {func(s *YearSettings) { s.PaymentNote = strings.Repeat("ğ", MaxNote+1) }, InvalidError{FieldPaymentNote, ReasonTooLong}},
		"a note not of text": {func(s *YearSettings) { s.PaymentNote = "elden\x00" }, InvalidError{FieldPaymentNote, ReasonFormat}},
	} {
		s := good
		c.change(&s)
		var invalid *InvalidError
		if _, err := s.checked(); !errors.As(err, &invalid) || *invalid != c.want {
			t.Errorf("%s: %v, want %v", name, err, &c.want)
		}
	}
	day := YearSettings{StartsOn: "2027-01-01", EndsOn: "2027-01-01", FeeKurus: 1, PaymentNote: strings.Repeat("ğ", MaxNote)}
	if _, err := day.checked(); err != nil {
		t.Errorf("a one day year with the longest note: %v", err)
	}
}

func TestEntriesAreChecked(t *testing.T) {
	t.Parallel()
	recorder := uuid.New()
	guest := Entry{SeasonID: uuid.New(), Name: "  Ayşe   Yılmaz ", Email: " Ayse@Example.TEST ", Method: MethodCash, RecordedBy: recorder}
	kept, err := guest.checked()
	if err != nil || kept.Name != "Ayşe Yılmaz" || kept.Email != "ayse@example.test" || kept.ReceivedBy != recorder || kept.ReceivedOn != "" {
		t.Fatalf("%+v, %v", kept, err)
	}
	invalid := func(field, reason string) error { return &InvalidError{Field: field, Reason: reason} }
	for name, c := range map[string]struct {
		change func(*Entry)
		want   error
	}{
		"nobody":                       {func(e *Entry) { e.Name, e.Email = "", " " }, invalid(FieldPerson, ReasonRequired)},
		"an account and an address":    {func(e *Entry) { e.UserID = uuid.New() }, invalid(FieldPerson, ReasonFormat)},
		"no name":                      {func(e *Entry) { e.Name = " " }, invalid(FieldName, ReasonRequired)},
		"a long name":                  {func(e *Entry) { e.Name = strings.Repeat("ş", MaxName+1) }, invalid(FieldName, ReasonTooLong)},
		"a name not of text":           {func(e *Entry) { e.Name = "Ay\x07şe" }, invalid(FieldName, ReasonFormat)},
		"no address":                   {func(e *Entry) { e.Email = "" }, invalid(FieldEmail, ReasonRequired)},
		"no address at all":            {func(e *Entry) { e.Email = "ayse" }, invalid(FieldEmail, ReasonFormat)},
		"a letter mailboxes lack":      {func(e *Entry) { e.Email = "ayşe@example.test" }, invalid(FieldEmail, ReasonASCII)},
		"a dotted capital":             {func(e *Entry) { e.Email = "İREM@example.test" }, invalid(FieldEmail, ReasonASCII)},
		"such a letter in the domain":  {func(e *Entry) { e.Email = "ayse@örnek.test" }, invalid(FieldEmail, ReasonASCII)},
		"two addresses":                {func(e *Entry) { e.Email = "a@example.test, b@example.test" }, invalid(FieldEmail, ReasonFormat)},
		"the club's own":               {func(e *Entry) { e.Email = "ayse.yilmaz@YildizSkyLab.com" }, ErrAddressRefused},
		"the club's own, a subdomain":  {func(e *Entry) { e.Email = "ayse@posta.yildizskylab.com" }, ErrAddressRefused},
		"no method":                    {func(e *Entry) { e.Method = "" }, invalid(FieldMethod, ReasonRequired)},
		"a method the club has not":    {func(e *Entry) { e.Method = "card" }, invalid(FieldMethod, ReasonFormat)},
		"a day that is none":           {func(e *Entry) { e.ReceivedOn = "2027-02-30" }, invalid(FieldReceivedOn, ReasonFormat)},
		"a key longer than it is read": {func(e *Entry) { e.RequestKey = strings.Repeat("k", maxRequestKey+1) }, ErrKeyTooLong},
	} {
		e := guest
		c.change(&e)
		if _, err := e.checked(); err == nil || err.Error() != c.want.Error() {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if got := (Entry{RequestKey: "stant-1"}).requestHash(); len(got) != 64 || strings.Contains(got, "stant") {
		t.Errorf("what is kept of the key: %q", got)
	}
	if got := (Entry{}).requestHash(); got != "" {
		t.Errorf("no key, but %q is kept", got)
	}
}

// The same key again is the same request while what the record still holds
// says so; what went from it since is not held against the request.
func TestARepeatedRequestIsRecognised(t *testing.T) {
	t.Parallel()
	season, member, receiver := uuid.New(), uuid.New(), uuid.New()
	account := Entry{SeasonID: season, UserID: member, Method: MethodCash, ReceivedBy: receiver}
	address := Entry{SeasonID: season, Name: "Ayşe Yılmaz", Email: "ayse@example.test", Method: MethodCash, ReceivedBy: receiver, ReceivedOn: "2026-12-24"}
	onAccount := Membership{SeasonID: season, UserID: &member, Name: "Ayşe Yılmaz", Email: "ayse@example.test", LinkSource: LinkWrite,
		Method: MethodCash, ReceivedBy: &Actor{ID: receiver}, ReceivedOn: "2026-12-24"}
	onAddress := onAccount
	onAddress.UserID, onAddress.LinkSource = nil, ""
	linked := onAccount
	linked.LinkSource = LinkSync
	erased := onAddress
	erased.Name, erased.Email, erased.ReceivedBy = "", "", nil
	with := func(e Entry, change func(*Entry)) Entry { change(&e); return e }
	for _, c := range []struct {
		name  string
		entry Entry
		first Membership
		want  bool
	}{
		{"the account", account, onAccount, true},
		{"the address", address, onAddress, true},
		{"the address, linked since", address, linked, true},
		{"the address, erased since", address, erased, true},
		{"the account, erased since", account, erased, true},
		{"another account", with(account, func(e *Entry) { e.UserID = uuid.New() }), onAccount, false},
		{"the account for the address", account, onAddress, false},
		{"the address for the account", address, onAccount, false},
		{"another address", with(address, func(e *Entry) { e.Email = "baska@example.test" }), onAddress, false},
		{"another name", with(address, func(e *Entry) { e.Name = "Ayşe Yıldız" }), onAddress, false},
		{"another year", with(account, func(e *Entry) { e.SeasonID = uuid.New() }), onAccount, false},
		{"another method", with(account, func(e *Entry) { e.Method = MethodTransfer }), onAccount, false},
		{"another day", with(account, func(e *Entry) { e.ReceivedOn = "2026-12-23" }), onAccount, false},
		{"another receiver", with(account, func(e *Entry) { e.ReceivedBy = uuid.New() }), onAccount, false},
	} {
		if got := c.entry.repeats(c.first); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
