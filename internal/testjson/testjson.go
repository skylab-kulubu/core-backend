// Package testjson looks into the JSON answers of tests.
package testjson

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// HasNumber is whether the JSON text raw holds number anywhere, as a number or
// as a word of a text. A search in the raw text would take the digits of a
// random id for it, too.
func HasNumber(t testing.TB, raw []byte, number float64) bool {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return holds(value, number)
}

func holds(value any, number float64) bool {
	switch v := value.(type) {
	case float64:
		return v == number
	case string:
		return slices.Contains(strings.Fields(v), strconv.FormatFloat(number, 'f', -1, 64))
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return holds(e, number) })
	case map[string]any:
		for _, e := range v {
			if holds(e, number) {
				return true
			}
		}
	}
	return false
}
