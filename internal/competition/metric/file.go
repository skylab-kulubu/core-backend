package metric

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// Limits of a file.
const (
	// MaxRows bounds the rows of a key, and so of a file of predictions.
	MaxRows = 200_000
	// MaxCellBytes bounds an id, a label and a column's name.
	MaxCellBytes = 200
	// MaxNumber bounds a number either way: an error is at most a score then.
	MaxNumber = 500_000_000
)

// What is wrong with a file.
const (
	// ErrUnreadable is a file that is no CSV of UTF-8 text with two columns.
	ErrUnreadable = "unreadable"
	// ErrColumns is a header without names, or not the key's.
	ErrColumns = "columns"
	// ErrRowCount is too few or too many rows.
	ErrRowCount = "row_count"
	// ErrRowTwice is an id a second time, ErrRowUnknown one the key has not.
	ErrRowTwice   = "row_twice"
	ErrRowUnknown = "row_unknown"
	// ErrValue is an empty value, or one that is no number where the metric
	// needs one.
	ErrValue = "value"
)

// FileError is a file that cannot be scored: why, and the line at fault, 0
// when it is none. It has nothing of what the file or the key says.
type FileError struct {
	Reason string
	Line   int
}

func (e *FileError) Error() string {
	if e.Line == 0 {
		return "metric: the file cannot be scored: " + e.Reason
	}
	return "metric: the file cannot be scored: " + e.Reason + " on line " + strconv.Itoa(e.Line)
}

type table struct {
	columns [2]string
	rows    []row
}

type row struct {
	id, value string
	// number is the value's where the metric needs one.
	number float64
	line   int
}

// checkEvery is after how many rows a reading looks at its context.
const checkEvery = 4096

// read reads a CSV file with a header: a row's id and its value.
func read(ctx context.Context, data []byte, kind scoring.MetricKind) (table, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return table{}, &FileError{Reason: ErrUnreadable}
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord, r.ReuseRecord = 2, true
	var out table
	for {
		cells, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var at *csv.ParseError
			if errors.As(err, &at) {
				return table{}, &FileError{Reason: ErrUnreadable, Line: at.Line}
			}
			return table{}, &FileError{Reason: ErrUnreadable}
		}
		line, _ := r.FieldPos(0)
		id, value := strings.TrimSpace(cells[0]), strings.TrimSpace(cells[1])
		if len(id) > MaxCellBytes || len(value) > MaxCellBytes {
			return table{}, &FileError{Reason: ErrUnreadable, Line: line}
		}
		if out.columns == ([2]string{}) {
			if id == "" || value == "" || id == value {
				return table{}, &FileError{Reason: ErrColumns, Line: line}
			}
			out.columns = [2]string{strings.Clone(id), strings.Clone(value)}
			continue
		}
		if len(out.rows) == MaxRows {
			return table{}, &FileError{Reason: ErrRowCount}
		}
		if len(out.rows)%checkEvery == 0 {
			if err := ctx.Err(); err != nil {
				return table{}, err
			}
		}
		if id == "" || value == "" {
			return table{}, &FileError{Reason: ErrValue, Line: line}
		}
		one := row{id: strings.Clone(id), line: line}
		if kind.Numeric() {
			number, ok := parseNumber(value)
			if !ok {
				return table{}, &FileError{Reason: ErrValue, Line: line}
			}
			one.number = number
		} else {
			one.value = strings.Clone(value)
		}
		out.rows = append(out.rows, one)
	}
	if out.columns == ([2]string{}) {
		return table{}, &FileError{Reason: ErrUnreadable}
	}
	return out, nil
}

// parseNumber is a decimal, an exponent allowed: no infinity, no hexadecimal
// and none past MaxNumber.
func parseNumber(s string) (float64, bool) {
	if strings.Trim(s, "0123456789+-.eE") != "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && v >= -MaxNumber && v <= MaxNumber
}
