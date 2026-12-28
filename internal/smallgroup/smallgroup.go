// Package smallgroup is the one rule that keeps a figure of a News from
// pointing at a few people (docs/news-workflow.md "Measures"): what a group of
// fewer than Min did is not given, nor any figure it could be worked out from
// by subtraction. Each function says which group its rule looks at.
package smallgroup

import (
	"cmp"
	"slices"
)

// Min is the smallest count that is given.
const Min = 10

// Other names the row a breakdown's small rows are added up in.
const Other = "other"

// Few reports whether a group of n is too small to say what its people did.
func Few(n int64) bool { return n < Min }

// Withheld reports whether a count of n is not given: 1 to Min-1. Zero is
// really none, and is given.
func Withheld(n int64) bool { return n > 0 && Few(n) }

// Part is a part of a total that is given beside it: nil when the part is
// withheld, or when the rest of the total is. No part at all is zero.
func Part(total, part int64) *int64 {
	if part != 0 && (Withheld(part) || Withheld(total-part)) {
		return nil
	}
	return &part
}

// Rate adds up groups and how many of each did something, for one rate of them
// all. A group of fewer than Min is left out whole, never a part of a sum: a
// sum less the others it is made of says nothing about it, not even when it is
// the only one left out.
type Rate struct {
	// Of and Did are the sums, nil while no group is in them: Of is never 1 to
	// Min-1.
	Of, Did *int64
	// Left are the groups left out for being few.
	Left int64
}

// Add adds a group of of people, did of whom did it; few: it is known to be
// one of fewer than Min, whatever is known of it. A group is out of the rate
// while either figure is not known.
func (r *Rate) Add(of, did *int64, few bool) {
	if few || of != nil && Withheld(*of) {
		r.Left++
		return
	}
	if of == nil || did == nil || *of == 0 {
		return
	}
	if r.Of == nil {
		r.Of, r.Did = new(int64), new(int64)
	}
	*r.Of += *of
	*r.Did += *did
}

// Row is one line of a breakdown whose rows add up to a total that is given.
type Row struct {
	Name  string
	Count int64
}

// Rows is a breakdown as it is given, the largest first and Other last: the
// withheld rows are added up in Other, and when that is withheld too, the
// smallest row left joins it. False when no row is left to show beside them:
// the breakdown is not given. Rows of zero are left out.
func Rows(rows []Row) ([]Row, bool) {
	kept := []Row{}
	var other int64
	withheld := false
	for _, r := range rows {
		switch {
		case r.Count <= 0:
		case r.Name == Other:
			other += r.Count
		case Withheld(r.Count):
			other += r.Count
			withheld = true
		default:
			kept = append(kept, r)
		}
	}
	slices.SortFunc(kept, func(a, b Row) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	if Withheld(other) {
		withheld = true
		if len(kept) > 0 {
			other += kept[len(kept)-1].Count
			kept = kept[:len(kept)-1]
		}
	}
	if withheld && len(kept) == 0 {
		return nil, false
	}
	if other > 0 {
		kept = append(kept, Row{Name: Other, Count: other})
	}
	return kept, true
}

// Series is a total's counts over time as they are given, each in its place:
// nil where one is withheld. When the withheld ones add up to fewer than Min,
// the smallest of the others is withheld with them; with none left to
// withhold, the whole series is nil. withheld reports whether anything is.
func Series(counts []int64) (given []*int64, withheld bool) {
	given = make([]*int64, len(counts))
	var hidden int64
	smallest := -1
	for i, n := range counts {
		switch {
		case Withheld(n):
			hidden += n
		default:
			given[i] = &n
			if n > 0 && (smallest < 0 || n < counts[smallest]) {
				smallest = i
			}
		}
	}
	switch {
	case hidden == 0:
		return given, false
	case !Few(hidden):
	case smallest < 0:
		return nil, true
	default:
		given[smallest] = nil
	}
	return given, true
}
