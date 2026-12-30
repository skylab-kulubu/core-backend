package user

import (
	"context"
	"slices"
	"strings"
	"unicode"
)

// nameFold maps the letters a Turkish name is written with to the letter
// they are typed as without a Turkish keyboard: ı, I, İ and i are all i; ç
// c, ğ g, ö o, ş s, ü u, and the circumflexed vowels their plain ones. -1
// drops the rune: the combining dot above (U+0307) that İ leaves when it is
// written decomposed or lower-cased elsewhere. The one table of core's
// people searches (identity's too); the migration's core_name_fold
// (db/migrations/20261206160000) is the same in Postgres, and a test holds
// the two together.
var nameFold = map[rune]rune{
	'ı': 'i', 'İ': 'i', 'I': 'i', 'î': 'i', 'Î': 'i',
	'ç': 'c', 'Ç': 'c',
	'ğ': 'g', 'Ğ': 'g',
	'ö': 'o', 'Ö': 'o',
	'ş': 's', 'Ş': 's',
	'ü': 'u', 'Ü': 'u', 'û': 'u', 'Û': 'u',
	'â': 'a', 'Â': 'a',
	'\u0307': -1,
}

// FoldName is s as a people search compares it: the Turkish letters folded
// (nameFold), everything else lower case: "Kıvanç", "KIVANÇ" and "kivanc"
// are "kivanc", "ÉLODIE" is "élodie".
func FoldName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if folded, ok := nameFold[r]; ok {
			if folded >= 0 {
				b.WriteRune(folded)
			}
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// foldedLetters are the letters nameFold folds to: each stands for more
// than one spelling.
var foldedLetters = func() map[rune]bool {
	letters := map[rune]bool{}
	for _, folded := range nameFold {
		letters[folded] = true
	}
	return letters
}()

// FoldPattern is word as an infix pattern, "*" for any run of characters,
// for a search that lower-cases but does not fold (Keycloak's): every letter
// with more than one spelling (foldedLetters) is a "*", so "isik" and "Işık"
// are both "*k*" and find each other. It finds more than it should; the
// caller matches what came back by FoldName.
func FoldPattern(word string) string {
	pattern := []rune{'*'}
	for _, r := range FoldName(word) + "*" {
		if foldedLetters[r] {
			r = '*'
		}
		if r != '*' || pattern[len(pattern)-1] != '*' {
			pattern = append(pattern, r)
		}
	}
	return string(pattern)
}

// foldsToNothing is a query that is not empty but folds to nothing: it
// finds nobody, not everybody.
func foldsToNothing(query string) bool {
	return query != "" && FoldName(query) == ""
}

// nameSearchUpper ends the range of a prefix: no name has a character past
// it, so prefix <= name < prefix+nameSearchUpper is "name starts with prefix"
// in byte order (text_pattern_ops).
const nameSearchUpper = "\U0010FFFF"

// nameSearchSQL is the name search's ids ($1 the folded prefix, $2 its end,
// $3 the limit): the plan reads each folded name index for its range.
const nameSearchSQL = `
	SELECT id FROM users
	WHERE account_state = 'active' AND (
		(core_name_fold(first_name) ~>=~ $1 AND core_name_fold(first_name) ~<~ $2)
		OR (core_name_fold(last_name) ~>=~ $1 AND core_name_fold(last_name) ~<~ $2))
	ORDER BY core_name_fold(last_name), core_name_fold(first_name), id
	LIMIT $3`

// SearchNames is the active people whose given or family name, folded
// (FoldName), starts with prefix (folded as well), by folded family name,
// given name and id, at most limit. An empty prefix or limit finds nobody.
// Read through the folded name indexes: a range on each, so the plan is the
// same whatever the prefix.
func (s *PostgresStore) SearchNames(ctx context.Context, prefix string, limit int) ([]User, error) {
	prefix = FoldName(strings.TrimSpace(prefix))
	if prefix == "" || limit < 1 {
		return []User{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+userCols+` FROM users WHERE id IN (`+nameSearchSQL+`)
		ORDER BY core_name_fold(last_name), core_name_fold(first_name), id`, prefix, prefix+nameSearchUpper, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SearchNames is PostgresStore.SearchNames over the memory store.
func (s *MemoryStore) SearchNames(_ context.Context, prefix string, limit int) ([]User, error) {
	prefix = FoldName(strings.TrimSpace(prefix))
	if prefix == "" || limit < 1 {
		return []User{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]User, 0)
	for _, u := range s.byID {
		if u.AccountState != AccountActive {
			continue
		}
		if strings.HasPrefix(FoldName(u.FirstName), prefix) || strings.HasPrefix(FoldName(u.LastName), prefix) {
			out = append(out, u)
		}
	}
	slices.SortFunc(out, func(a, b User) int {
		if c := strings.Compare(FoldName(a.LastName), FoldName(b.LastName)); c != 0 {
			return c
		}
		if c := strings.Compare(FoldName(a.FirstName), FoldName(b.FirstName)); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
