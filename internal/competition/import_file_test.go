package competition_test

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func TestServiceImportFilesRefused(t *testing.T) {
	t.Parallel()
	runImportFilesRefused(t, newFixture(t, memoryStore))
}

func TestPostgresImportFilesRefused(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportFilesRefused(t, f)
}

// What core cannot read for certain it refuses whole, before it looks for
// anybody.
func runImportFilesRefused(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, pr := f.create(t), f.problems(t, 1)
	utf16 := func(text string) string {
		out := "\xff\xfe"
		for _, r := range text {
			out += string([]byte{byte(r), byte(r >> 8)})
		}
		return out
	}
	const question = "ad;soru;sonuç;zaman\n"
	wide := strings.Repeat(";", competition.MaxImportColumns-1)
	var (
		ambiguous error = competition.ErrImportColumnsAmbiguous
		none      error
	)
	for name, tc := range map[string]struct {
		items         bool
		format        competition.ImportFormat
		file, mapping string
		want          error
	}{
		"utf-16":                    {file: utf16("ad;puan\nAda;1\n"), want: ticket.ErrImportUnreadable},
		"a NUL in an address":       {file: "eposta;puan\na\x00@example.test;1\n", want: ticket.ErrImportUnreadable},
		"a NUL in a CTFd file":      {format: competition.ImportCTFd, file: "place,user name,user email,score\n1,a\x00,b@example.test,3", want: ticket.ErrImportUnreadable},
		"a NUL in the mapping":      {file: "handle;puan\nada;1\n", mapping: "handle;eposta\nada;a\x00@example.test\n", want: competition.ErrImportMapping},
		"two totals":                {file: "ad;puan;score\nAda;1;2\n", want: ambiguous},
		"the same total twice":      {file: "ad;puan;Puan\nAda;1;1\n", want: ambiguous},
		"two names":                 {file: "ad;isim;puan\nAda;Grace;1\n", want: ambiguous},
		"two addresses":             {file: "eposta;email;puan\na@example.test;b@example.test;1\n", want: ambiguous},
		"two teams":                 {file: "takım;team;puan\nA;B;1\n", want: ambiguous},
		"two accounts":              {file: "handle;username;puan\nA;B;1\n", want: ambiguous},
		"two places":                {file: "ad;puan;derece;rank\nAda;1;1;2\n", want: ambiguous},
		"two times":                 {items: true, file: "ad;soru;sonuç;zaman;tarih\nAda;A;kabul;;\n", want: ambiguous},
		"two questions":             {items: true, file: "ad;soru;problem;sonuç;zaman\nAda;A;B;kabul;\n", want: ambiguous},
		"two totals nobody reads":   {items: true, file: "ad;soru;sonuç;zaman;puan;toplam\nAda;A;kabul;2026-12-01T10:20:00Z;1;2\n", want: none},
		"a name and an address":     {file: "ad;eposta;puan\nAda;a@example.test;1\n", want: none},
		"CTFd's score twice":        {format: competition.ImportCTFd, file: "place,user name,user email,score,Score\n1,a,b,3,4", want: ambiguous},
		"CTFd with a field Team":    {format: competition.ImportCTFd, file: "place,user name,user email,score,team,team\n1,a,b,3,x,y", want: none},
		"two people in the mapping": {file: "handle;puan\nada;1\n", mapping: "handle;ad;isim\nada;Ada;Grace\n", want: competition.ErrImportMapping},
		"as many cells as may be":   {file: "ad;puan" + wide[1:] + "\nAda;1\n", want: none},
		"a cell too many":           {file: "ad;puan\nAda;1\nAda;1" + wide + "\n", want: &competition.ImportSizeError{Columns: true, Max: 100}},
		"a mapping too wide":        {file: "handle;puan\nada;1\n", mapping: "handle;ad\nada;Ada" + wide + "\n", want: &competition.ImportSizeError{Columns: true, Max: 100}},
		"separators in one cell":    {file: "ad;puan\n\"Ada" + wide + wide + "\";1\n", want: none},
	} {
		in := competition.ImportInput{Format: tc.format, File: []byte(tc.file), Mapping: []byte(tc.mapping)}
		if in.Format == "" {
			in.Format = competition.ImportCSV
		}
		id := c.ID
		if tc.items {
			id = pr.id
		}
		_, err := f.svc.PreviewImport(ctx, agcLeader, id, in)
		var size *competition.ImportSizeError
		if errors.As(tc.want, &size) {
			var got *competition.ImportSizeError
			if !errors.As(err, &got) || *got != *size {
				t.Errorf("%s: %v", name, err)
			}
		} else if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}

	// A time no contest had is a broken file's.
	codeforcesAt := func(seconds string) competition.ImportInput {
		raw := strings.Replace(string(codeforces([5]any{"ada", "A", "OK", 5, "CONTESTANT"})), fmt.Sprint(minute(5).Unix()), seconds, 1)
		return competition.ImportInput{Format: competition.ImportCodeforces, File: []byte(raw), Mapping: []byte("handle;ad\nada;Yarışmacı A\n")}
	}
	for _, seconds := range []string{"0", "-1", "946684799", "4133980800", "9223372036854775807", "-9223372036854775808"} {
		if got := refusals(f.previewImport(t, pr.id, codeforcesAt(seconds))); got != "1 time_invalid x1" {
			t.Errorf("%s seconds: %s", seconds, got)
		}
	}
	for _, at := range []string{"0001-01-01T00:00:00Z", "31.12.1999 12:00", "9999-12-31T23:59:59Z"} {
		if got := refusals(f.previewImport(t, pr.id, competition.ImportInput{Format: competition.ImportCSV, File: []byte(question + "Yarışmacı A;A;kabul;" + at)})); got != "2 time_invalid x1" {
			t.Errorf("%s: %s", at, got)
		}
	}
}

// A separator before three digits may group thousands: nobody's score is
// guessed.
func TestServiceImportPoints(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	c := f.create(t)
	if _, err := f.svc.AddEntrants(t.Context(), agcLeader, c.ID, ids(f.guest(t, "Ada", "Lovelace").ID)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		separator, cell string
		points          float64
		refused         bool
	}{
		{";", "1.234", 0, true},
		{";", "1,234", 0, true},
		{";", "-12.500", 0, true},
		{"\t", "123.456", 0, true},
		{";", "1.234,5", 0, true},
		{";", "1,234.5", 0, true},
		{";", "1.234.567", 0, true},
		{";", "0.125", 0.125, false},
		{";", "0,125", 0.125, false},
		{";", "1234.567", 1234.567, false},
		{";", "12.5", 12.5, false},
		{";", "12,75", 12.75, false},
		{";", "-3", -3, false},
		{",", "1.234", 1.234, false},
		{",", `"1,234"`, 0, true},
		{",", `"12,5"`, 0, true},
	} {
		p := f.previewImport(t, c.ID, competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad" + tc.separator + "puan\nAda Lovelace" + tc.separator + tc.cell)})
		switch {
		case tc.refused && refusals(p) != "2 points_invalid x1":
			t.Errorf("%q: refused %q, %+v", tc.cell, refusals(p), p.Entrants)
		case !tc.refused && (len(p.Entrants) != 1 || *p.Entrants[0].Points != scoring.Points(tc.points*scoring.Scale)):
			t.Errorf("%q: refused %q, %+v", tc.cell, refusals(p), p.Entrants)
		}
	}
}

// contest.status' answer is read as JSON is, though a submission at a time.
func TestServiceImportCodeforcesAnswer(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	pr := f.problems(t, 1)
	const one = `{"creationTimeSeconds":1796119500,"problem":{"index":"A"},"author":{"participantType":"CONTESTANT","members":[{"handle":"ada"}]},"verdict":"OK"}`
	many := strings.Repeat("{},", competition.MaxImportedRows+1)
	for name, tc := range map[string]struct {
		file string
		want error
	}{
		"the status last":         {`{"result":[` + one + `],"comment":{"a":[1,{"b":null}]},"status":"OK"}`, nil},
		"no submission":           {`{"status":"OK","result":[]}`, ticket.ErrImportEmpty},
		"no list":                 {`{"status":"OK"}`, ticket.ErrImportEmpty},
		"failed":                  {`{"status":"FAILED","result":[` + one + `]}`, ticket.ErrImportUnreadable},
		"no status":               {`{"result":[` + one + `]}`, ticket.ErrImportUnreadable},
		"two lists":               {`{"status":"OK","result":[` + one + `],"result":[]}`, ticket.ErrImportUnreadable},
		"an object for the list":  {`{"status":"OK","result":{}}`, ticket.ErrImportUnreadable},
		"a list":                  {`[` + one + `]`, ticket.ErrImportUnreadable},
		"cut off in the list":     {`{"status":"OK","result":[` + one, ticket.ErrImportUnreadable},
		"cut off after the list":  {`{"status":"OK","result":[` + one + `]`, ticket.ErrImportUnreadable},
		"something after it":      {`{"status":"OK","result":[` + one + `]}{}`, ticket.ErrImportUnreadable},
		"no comma":                {`{"status":"OK","result":[` + one + one + `]}`, ticket.ErrImportUnreadable},
		"a comma too many":        {`{"status":"OK","result":[` + one + `,]}`, ticket.ErrImportUnreadable},
		"a text for the time":     {strings.Replace(`{"status":"OK","result":[`+one+`]}`, "1796119500", `"dün"`, 1), ticket.ErrImportUnreadable},
		"too many, then no JSON":  {`{"status":"OK","result":[` + many + `?`, &competition.ImportSizeError{}},
		"members that are none":   {strings.Replace(`{"status":"OK","result":[`+one+`]}`, `[{"handle":"ada"}]`, `{"handle":"ada"}`, 1), ticket.ErrImportUnreadable},
		"a crowd for a party":     {strings.Replace(`{"status":"OK","result":[`+one+`]}`, `{"handle":"ada"}`, `{"handle":"ada"}`+strings.Repeat(`,{"handle":"b"}`, 100), 1), ticket.ErrImportUnreadable},
		"no members":              {`{"status":"OK","result":[` + one + `,{"author":{"participantType":"CONTESTANT","members":null}}]}`, nil},
		"utf-16":                  {"\xff\xfe{\x00}\x00", ticket.ErrImportUnreadable},
		"nested without an end":   {`{"status":"OK","x":` + strings.Repeat("[", 1<<20), ticket.ErrImportUnreadable},
		"a NUL that is no escape": {strings.Replace(`{"status":"OK","result":[`+one+`]}`, "ada", "a\x00da", 1), ticket.ErrImportUnreadable},
	} {
		p, err := f.svc.PreviewImport(t.Context(), agcLeader, pr.id, competition.ImportInput{Format: competition.ImportCodeforces, File: []byte(tc.file), Mapping: []byte("handle;ad\nada;Yarışmacı A\n")})
		var size *competition.ImportSizeError
		switch {
		case errors.As(tc.want, &size):
			if !errors.As(err, &size) || !size.Rows {
				t.Errorf("%s: %v", name, err)
			}
		case !errors.Is(err, tc.want):
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		case err == nil && p.Written != 1:
			t.Errorf("%s: %+v", name, p)
		}
	}
}

// A file within the limit of bytes makes no more memory than one full of
// results does: the limits of rows and cells stop it while it is read. Not
// parallel, as it counts what the whole program allocates.
func TestImportFileMemory(t *testing.T) {
	f := newFixture(t, memoryStore)
	c, pr := f.create(t), f.problems(t, 1)
	full := func(head, unit, tail string) []byte {
		return []byte(head + strings.TrimSuffix(strings.Repeat(unit, (competition.MaxImportFileBytes-len(head)-len(tail))/len(unit)), ",") + tail)
	}
	for name, in := range map[string]competition.ImportInput{
		"empty submissions":     {Format: competition.ImportCodeforces, File: full(`{"status":"OK","result":[`, "{},", "]}")},
		"members of one":        {Format: competition.ImportCodeforces, File: full(`{"status":"OK","result":[{"author":{"participantType":"CONTESTANT","members":[`, "{},", "]}}]}")},
		"what is not read":      {Format: competition.ImportCodeforces, File: full(`{"status":"OK","x":[`, "[],", `],"result":[{}]}`)},
		"separators in one row": {Format: competition.ImportCSV, File: full("ad,puan\n", ",", "\n")},
		"wide rows":             {Format: competition.ImportCSV, File: full("ad,puan\n", strings.Repeat(",", 500)+"a\n", "")},
	} {
		id := c.ID
		if in.Format == competition.ImportCodeforces {
			id, in.Mapping = pr.id, []byte("handle;ad\nada;Yarışmacı A\n")
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := f.svc.PreviewImport(t.Context(), agcLeader, id, in)
		runtime.ReadMemStats(&after)
		if made := (after.TotalAlloc - before.TotalAlloc) >> 20; made > 100 {
			t.Errorf("%s: %d MiB allocated, %v", name, made, err)
		}
	}
}
