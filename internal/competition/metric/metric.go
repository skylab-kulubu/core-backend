// Package metric scores a file of predictions against an answer key
// (docs/competition-predictions.md). It reads two CSV files and counts: no I/O,
// no clock, and nothing a competitor wrote is ever run.
package metric

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"math"
	"slices"

	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// errorScale is what an error of 1 is in Points.
const errorScale = float64(scoring.Scale)

// Key is an answer key with its rows split in two: the public ones score what
// everybody may see while the contest runs, the private ones the result.
type Key struct {
	metric  scoring.MetricKind
	columns [2]string
	rows    map[string]answer
	// parts are how many rows the private and the public part have.
	parts [2]int
}

type answer struct {
	value  string
	number float64
	// part is partPrivate or partPublic, order the row's place in the key.
	part, order int
}

const (
	partPrivate = iota
	partPublic
)

// ReadKey reads an answer key for a metric. seed is the contest's own secret:
// with it the same rows are the public ones whatever their order in the file,
// and nobody without it can tell which they are. fraction of the rows, rounded,
// are public, and at least one is on either side.
func ReadKey(ctx context.Context, data []byte, kind scoring.MetricKind, seed []byte, fraction scoring.Points) (*Key, error) {
	table, err := read(ctx, data, kind)
	if err != nil {
		return nil, err
	}
	if len(table.rows) < 2 {
		return nil, &FileError{Reason: ErrRowCount}
	}
	k := &Key{metric: kind, columns: table.columns, rows: make(map[string]answer, len(table.rows))}
	type place struct {
		id     string
		digest [sha256.Size]byte
	}
	order := make([]place, len(table.rows))
	mac := hmac.New(sha256.New, seed)
	for i, row := range table.rows {
		if _, twice := k.rows[row.id]; twice {
			return nil, &FileError{Reason: ErrRowTwice, Line: row.line}
		}
		k.rows[row.id] = answer{value: row.value, number: row.number, order: i}
		mac.Reset()
		mac.Write([]byte(row.id))
		order[i].id = row.id
		mac.Sum(order[i].digest[:0])
	}
	slices.SortFunc(order, func(a, b place) int {
		return cmp.Or(slices.Compare(a.digest[:], b.digest[:]), cmp.Compare(a.id, b.id))
	})
	k.parts[partPublic] = PublicRows(len(order), fraction)
	k.parts[partPrivate] = len(order) - k.parts[partPublic]
	for _, p := range order[:k.parts[partPublic]] {
		row := k.rows[p.id]
		row.part = partPublic
		k.rows[p.id] = row
	}
	return k, nil
}

// PublicRows is how many of a key's n rows are public.
func PublicRows(n int, fraction scoring.Points) int {
	public := (n*int(fraction)*2 + scoring.Scale) / (2 * scoring.Scale)
	return min(max(public, 1), n-1)
}

// Rows is how many rows the key, and so every file of predictions, has.
func (k *Key) Rows() int { return len(k.rows) }

// Columns are the two columns of the key, and so of every file of predictions.
func (k *Key) Columns() [2]string { return k.columns }

// Score is what a file of predictions is worth on the public rows and on the
// private ones. It has the key's columns and every row of the key once, in any
// order. A *FileError says what is wrong with it.
func (k *Key) Score(ctx context.Context, data []byte) (public, private scoring.Points, err error) {
	table, err := read(ctx, data, k.metric)
	if err != nil {
		return 0, 0, err
	}
	if table.columns != k.columns {
		return 0, 0, &FileError{Reason: ErrColumns, Line: 1}
	}
	var sums [2]tally
	seen := make([]bool, len(k.rows))
	for _, row := range table.rows {
		truth, ok := k.rows[row.id]
		switch {
		case !ok:
			return 0, 0, &FileError{Reason: ErrRowUnknown, Line: row.line}
		case seen[truth.order]:
			return 0, 0, &FileError{Reason: ErrRowTwice, Line: row.line}
		}
		seen[truth.order] = true
		sums[truth.part].add(k.metric, truth, row)
	}
	if len(table.rows) != len(k.rows) {
		return 0, 0, &FileError{Reason: ErrRowCount}
	}
	return sums[partPublic].score(k.metric, k.parts[partPublic]), sums[partPrivate].score(k.metric, k.parts[partPrivate]), nil
}

// tally adds up one part of the rows.
type tally struct {
	right   int
	classes map[string]*class
	errors  float64
}

// class is what became of one label: rows that have it and were given it,
// rows that were only given it, and rows that only have it.
type class struct{ hit, given, missed int }

func (t *tally) class(label string) *class {
	if t.classes == nil {
		t.classes = map[string]*class{}
	}
	c, ok := t.classes[label]
	if !ok {
		c = &class{}
		t.classes[label] = c
	}
	return c
}

func (t *tally) add(kind scoring.MetricKind, truth answer, row row) {
	switch kind {
	case scoring.MetricAccuracy:
		if truth.value == row.value {
			t.right++
		}
	case scoring.MetricF1Macro:
		if truth.value == row.value {
			t.class(row.value).hit++
			return
		}
		t.class(row.value).given++
		t.class(truth.value).missed++
	case scoring.MetricRMSE:
		off := row.number - truth.number
		t.errors += float64(off * off)
	case scoring.MetricMAE:
		t.errors += math.Abs(row.number - truth.number)
	}
}

// score is the part's of n rows: a share out of 100, or, for an error, its
// negative, so that the higher score is always the better one.
func (t *tally) score(kind scoring.MetricKind, n int) scoring.Points {
	switch kind {
	case scoring.MetricAccuracy:
		return scoring.Points((2*100*scoring.Scale*t.right + n) / (2 * n))
	case scoring.MetricF1Macro:
		labels := make([]string, 0, len(t.classes))
		for label := range t.classes {
			labels = append(labels, label)
		}
		// Always added up in one order: the sum of fractions depends on it.
		slices.Sort(labels)
		sum := 0.0
		for _, label := range labels {
			c := t.classes[label]
			sum += float64(2*c.hit) / float64(2*c.hit+c.given+c.missed)
		}
		return scoring.Points(math.Round(sum / float64(len(labels)) * 100 * errorScale))
	case scoring.MetricRMSE:
		return -scoring.Points(math.Round(math.Sqrt(t.errors/float64(n)) * errorScale))
	default:
		return -scoring.Points(math.Round(t.errors / float64(n) * errorScale))
	}
}
