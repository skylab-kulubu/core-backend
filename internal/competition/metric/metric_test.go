package metric

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// seed is 0, 1, 2 … 31.
func seed() []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = byte(i)
	}
	return out
}

const (
	labels      = "kedi köpek kedi kuş köpek kedi kuş kuş kedi köpek köpek kedi kuş kedi köpek kuş kedi kedi köpek kuş"
	labelsSent  = "kedi kedi kedi kuş köpek kuş kuş köpek kedi köpek kedi kedi kuş kedi köpek kuş balık kedi köpek kedi"
	numbers     = "6.33 0.28 17.78 -2.46 13.76 7.8 -2.97 12.76 -3.69 10.18 -2.56 -1.83 9.86 23.94 -0.67 2.81 16.96 28.17 15.2 8.88"
	numbersSent = "6.94 0.19 18.82 -3.74 14.38 8.59 -4.29 16.2 -2.58 12.57 -3.8 -3.31 9.17 23.73 0.59 3.31 16.07 26.26 14.16 11.32"
)

// file has the values under the header id,label for the ids s1, s2 …
func file(values string) []byte {
	var b strings.Builder
	b.WriteString("id,label\n")
	for i, v := range strings.Fields(values) {
		fmt.Fprintf(&b, "s%d,%s\n", i+1, v)
	}
	return []byte(b.String())
}

func key(t *testing.T, values string, kind scoring.MetricKind) *Key {
	t.Helper()
	k, err := ReadKey(t.Context(), file(values), kind, seed(), 300)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// The values were worked out apart from this package, by each metric's
// definition: accuracy and macro F1 over the labels either file has, as
// scikit-learn's accuracy_score and f1_score(average="macro"), and the errors
// as its root_mean_squared_error and mean_absolute_error, negated.
func TestGoldenScores(t *testing.T) {
	for _, tc := range []struct {
		kind            scoring.MetricKind
		answers, sent   string
		public, private scoring.Points
	}{
		{scoring.MetricAccuracy, labels, labelsSent, 83333, 64286},
		{scoring.MetricF1Macro, labels, labelsSent, 82222, 49702},
		{scoring.MetricRMSE, numbers, numbersSent, -1548, -1409},
		{scoring.MetricMAE, numbers, numbersSent, -1430, -1126},
		{scoring.MetricAccuracy, labels, labels, 100000, 100000},
		{scoring.MetricF1Macro, labels, labels, 100000, 100000},
		{scoring.MetricRMSE, numbers, numbers, 0, 0},
		{scoring.MetricMAE, numbers, numbers, 0, 0},
	} {
		public, private, err := key(t, tc.answers, tc.kind).Score(t.Context(), file(tc.sent))
		if err != nil || public != tc.public || private != tc.private {
			t.Errorf("%s: %d and %d, %v; want %d and %d", tc.kind, public, private, err, tc.public, tc.private)
		}
	}
}

// Neither the order of the key's rows nor of the file's changes a score, and a
// change of a private row never moves the public one.
func TestTheSplitIsTheSeeds(t *testing.T) {
	k := key(t, labels, scoring.MetricAccuracy)
	var public []string
	for id, row := range k.rows {
		if row.part == partPublic {
			public = append(public, id)
		}
	}
	slices.Sort(public)
	if want := []string{"s1", "s15", "s18", "s19", "s20", "s7"}; !slices.Equal(public, want) {
		t.Fatalf("public rows %v, want %v", public, want)
	}
	lines := strings.Split(strings.TrimSpace(string(file(labels))), "\n")
	rand.Shuffle(len(lines)-1, func(i, j int) { lines[i+1], lines[j+1] = lines[j+1], lines[i+1] })
	shuffled, err := ReadKey(t.Context(), []byte(strings.Join(lines, "\r\n")), scoring.MetricAccuracy, seed(), 300)
	if err != nil {
		t.Fatal(err)
	}
	for id, row := range k.rows {
		if shuffled.rows[id].part != row.part {
			t.Fatalf("%s moved to the other part", id)
		}
	}
	for i := range 20 {
		sent := strings.Fields(labels)
		sent[i] = "yanlış"
		got, private, err := k.Score(t.Context(), file(strings.Join(sent, " ")))
		if err != nil {
			t.Fatal(err)
		}
		if isPublic := slices.Contains(public, fmt.Sprintf("s%d", i+1)); (got != 100000) != isPublic || (private != 100000) == isPublic {
			t.Errorf("row %d wrong: %d and %d", i+1, got, private)
		}
	}
	other, err := ReadKey(t.Context(), file(labels), scoring.MetricAccuracy, []byte("another"), 300)
	if err != nil {
		t.Fatal(err)
	}
	same := true
	for id, row := range k.rows {
		same = same && other.rows[id].part == row.part
	}
	if same {
		t.Error("another seed made the same split")
	}
}

func TestPublicRows(t *testing.T) {
	for _, tc := range []struct {
		n        int
		fraction scoring.Points
		want     int
	}{{10, 300, 3}, {5, 300, 2}, {2, 300, 1}, {2, 999, 1}, {3, 1, 1}, {1000, 1, 1}, {MaxRows, 999, 199800}} {
		if got := PublicRows(tc.n, tc.fraction); got != tc.want {
			t.Errorf("%d rows, %d: %d, want %d", tc.n, tc.fraction, got, tc.want)
		}
	}
}

func TestAFileThatCannotBeScored(t *testing.T) {
	const right = "id,label\na,1\nb,2\nc,3\n"
	k, err := ReadKey(t.Context(), []byte(right), scoring.MetricRMSE, seed(), 300)
	if err != nil || k.Rows() != 3 || k.Columns() != [2]string{"id", "label"} {
		t.Fatalf("%+v, %v", k, err)
	}
	for name, tc := range map[string]struct {
		sent string
		want FileError
	}{
		"empty":                {"", FileError{ErrUnreadable, 0}},
		"no text":              {"\x89PNG\x00", FileError{ErrUnreadable, 0}},
		"not UTF-8":            {"id,label\na,\xff\n", FileError{ErrUnreadable, 0}},
		"another header":       {"id,value\na,1\nb,2\nc,3\n", FileError{ErrColumns, 1}},
		"no header":            {"a,1\nb,2\nc,3\n", FileError{ErrColumns, 1}},
		"a header of one name": {"id,id\na,1\n", FileError{ErrColumns, 1}},
		"three columns":        {"id,label\na,1,1\n", FileError{ErrUnreadable, 2}},
		"an open quote":        {"id,label\na,\"1\nb,2\n", FileError{ErrUnreadable, 3}},
		"a long cell":          {"id,label\n" + strings.Repeat("a", MaxCellBytes+1) + ",1\n", FileError{ErrUnreadable, 2}},
		"too few rows":         {"id,label\na,1\nb,2\n", FileError{ErrRowCount, 0}},
		"only a header":        {"id,label\n", FileError{ErrRowCount, 0}},
		"a row twice":          {"id,label\na,1\nb,2\na,3\n", FileError{ErrRowTwice, 4}},
		"an unknown row":       {"id,label\na,1\nb,2\nd,3\n", FileError{ErrRowUnknown, 4}},
		"no value":             {"id,label\na,1\nb,\nc,3\n", FileError{ErrValue, 3}},
		"no number":            {"id,label\na,1\nb,iki\nc,3\n", FileError{ErrValue, 3}},
		"no finite number":     {"id,label\na,1\nb,2\nc,NaN\n", FileError{ErrValue, 4}},
		"infinity":             {"id,label\na,1\nb,2\nc,Inf\n", FileError{ErrValue, 4}},
		"a huge number":        {"id,label\na,1\nb,2\nc,1e300\n", FileError{ErrValue, 4}},
		"a hexadecimal number": {"id,label\na,1\nb,2\nc,0x1p-2\n", FileError{ErrValue, 4}},
	} {
		var refused *FileError
		if _, _, err := k.Score(t.Context(), []byte(tc.sent)); !errors.As(err, &refused) || *refused != tc.want {
			t.Errorf("%s: %v, want %v", name, err, &tc.want)
		}
	}
	for name, sent := range map[string]string{
		"in another order": "id,label\nc,3\na,1\nb,2\n", "with a mark and spaces": "\ufeffid , label\r\na, 1\r\nb, 2.0\r\nc ,3e0\r\n\r\n",
	} {
		if public, private, err := k.Score(t.Context(), []byte(sent)); err != nil || public != 0 || private != 0 {
			t.Errorf("%s: %d, %d, %v", name, public, private, err)
		}
	}
}

func TestAKeyThatIsNone(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want FileError
	}{
		"one row":     {"id,label\na,1\n", FileError{ErrRowCount, 0}},
		"a row twice": {"id,label\na,1\nb,2\na,1\n", FileError{ErrRowTwice, 4}},
		"no number":   {"id,label\na,1\nb,x\n", FileError{ErrValue, 3}},
	} {
		var refused *FileError
		if _, err := ReadKey(t.Context(), []byte(tc.file), scoring.MetricMAE, seed(), 300); !errors.As(err, &refused) || *refused != tc.want {
			t.Errorf("%s: %v, want %v", name, err, &tc.want)
		}
	}
	var many strings.Builder
	many.WriteString("id,label\n")
	for i := range MaxRows + 1 {
		fmt.Fprintf(&many, "%d,1\n", i)
	}
	var refused *FileError
	if _, err := ReadKey(t.Context(), []byte(many.String()), scoring.MetricMAE, seed(), 300); !errors.As(err, &refused) || refused.Reason != ErrRowCount {
		t.Errorf("too many rows: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadKey(ctx, file(labels), scoring.MetricAccuracy, seed(), 300); !errors.Is(err, context.Canceled) {
		t.Errorf("a reading that was given up: %v", err)
	}
}

// What a competitor wrote is in no answer.
func TestAFileErrorSaysNothingOfTheFile(t *testing.T) {
	_, err := ReadKey(t.Context(), []byte("id,label\nada,çok gizli\nada,x\n"), scoring.MetricMAE, seed(), 300)
	if err == nil || strings.Contains(err.Error(), "ada") || strings.Contains(err.Error(), "gizli") {
		t.Fatalf("%v", err)
	}
}
