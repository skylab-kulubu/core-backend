package news

import (
	"strings"
	"unicode"
)

// MaxSlug is a slug's length at most; Slugify cuts at a word's end before
// it.
const MaxSlug = 80

// turkishLetters are the letters a slug spells in ASCII (Turkish first,
// then the circumflexed vowels and the other Latin letters a title uses).
var turkishLetters = strings.NewReplacer(
	"ç", "c", "Ç", "c", "ğ", "g", "Ğ", "g", "ı", "i", "I", "i", "İ", "i", "ö", "o", "Ö", "o",
	"ş", "s", "Ş", "s", "ü", "u", "Ü", "u", "â", "a", "Â", "a", "î", "i", "Î", "i", "û", "u", "Û", "u",
	"é", "e", "è", "e", "ê", "e", "ë", "e", "á", "a", "à", "a", "ä", "a", "ó", "o", "ò", "o",
	"ú", "u", "ù", "u", "ñ", "n", "ß", "ss", "&", " ve ",
)

// Slugify is a title's slug (spec §4.1): Turkish letters spelled in ASCII
// ("Çağrı Şenliği" is cagri-senligi), lower case, words joined by "-",
// nothing else, at most MaxSlug long. A title with no letter or digit is
// "haber". The workflow fixes a News's slug at its first approval and
// makes it unique (ticket 09, Store.SlugTaken).
func Slugify(title string) string {
	s := strings.ToLower(turkishLetters.Replace(title))
	var b strings.Builder
	dash := false
	for _, r := range s {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		default:
			dash = true
		}
	}
	out := b.String()
	for len(out) > MaxSlug {
		cut := strings.LastIndexByte(out[:MaxSlug], '-')
		if cut <= 0 {
			out = out[:MaxSlug]
			break
		}
		out = out[:cut]
	}
	if out == "" {
		return "haber"
	}
	return out
}
