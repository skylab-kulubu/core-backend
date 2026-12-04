package user

import (
	"context"
	"slices"
	"strings"
	"unicode"
)

// nameFold maps the letters a Turkish name is written with to the letter
// they are typed as without a Turkish keyboard, as the migration's
// core_name_fold does in Postgres (db/migrations/20261206160000): ı, I, İ
// and i are all i; ç c, ğ g, ö o, ş s, ü u, and the circumflexed vowels
// their plain ones.
var nameFold = map[rune]rune{
	'ı': 'i', 'İ': 'i', 'I': 'i', 'î': 'i', 'Î': 'i',
	'ç': 'c', 'Ç': 'c',
	'ğ': 'g', 'Ğ': 'g',
	'ö': 'o', 'Ö': 'o',
	'ş': 's', 'Ş': 's',
	'ü': 'u', 'Ü': 'u', 'û': 'u', 'Û': 'u',
	'â': 'a', 'Â': 'a',
}

// FoldName is s as the name search compares it: the Turkish letters folded
// (nameFold), then lower case: "Kıvanç" and "KIVANÇ" are "kivanc".
func FoldName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if folded, ok := nameFold[r]; ok {
			r = folded
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// nameSearchUpper ends the range of a prefix: no name has a character past
// it, so prefix <= name < prefix+nameSearchUpper is "name starts with prefix"
// in byte order (text_pattern_ops).
const nameSearchUpper = "\U0010FFFF"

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
	rows, err := s.pool.Query(ctx, `
		SELECT `+userCols+`
		FROM users
		WHERE account_state = 'active' AND (
			(core_name_fold(first_name) ~>=~ $1 AND core_name_fold(first_name) ~<~ $2)
			OR (core_name_fold(last_name) ~>=~ $1 AND core_name_fold(last_name) ~<~ $2))
		ORDER BY core_name_fold(last_name), core_name_fold(first_name), id
		LIMIT $3`, prefix, prefix+nameSearchUpper, limit)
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
