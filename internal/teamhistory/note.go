package teamhistory

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// section is one heading of a lesson's note.
type section struct{ heading, column string }

// lessonSections are a lesson's columns in the note's order, after its
// description.
var lessonSections = []section{
	{"Temel kavramlar", "key_concepts"},
	{"Yazım kuralları", "syntax_rules"},
	{"Kod örnekleri", "code_snippets"},
	{"Gerçek hayattan örnekler", "real_world_examples"},
	{"Alıştırmalar", "exercises"},
}

// markdown renders a JSON value as Markdown whatever its shape: a list as
// bullets, an object as its values in the order written, code as a block.
// A text that is no JSON is itself. column is where it was: a text of a
// column of code is code.
func markdown(raw, column string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	v, err := decodeOrdered(dec)
	if err != nil || dec.More() {
		return render(raw, column)
	}
	return strings.TrimSpace(render(v, column))
}

// field is one member of an object, kept in the order written.
type field struct {
	key   string
	value any
}

func decodeOrdered(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if delim == '[' {
		list := []any{}
		for dec.More() {
			v, err := decodeOrdered(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	object := []field{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		v, err := decodeOrdered(dec)
		if err != nil {
			return nil, err
		}
		object = append(object, field{key.(string), v})
	}
	_, err = dec.Token()
	return object, err
}

// codeKeys are the members whose text is code, titleKeys those that name
// their object.
var (
	codeKeys  = map[string]bool{"code_snippets": true, "code": true, "snippet": true, "syntax": true, "example_code": true, "solution": true, "starter_code": true}
	titleKeys = map[string]bool{"title": true, "name": true, "concept": true, "rule": true, "question": true, "heading": true}
)

func render(v any, key string) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		text := strings.Trim(v, "\r\n")
		if text != "" && codeKeys[strings.ToLower(key)] {
			return fenced(text)
		}
		return strings.TrimSpace(text)
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "Evet"
		}
		return "Hayır"
	case []any:
		var blocks []string
		plain := true
		for _, one := range v {
			_, object := one.([]field)
			text := render(one, key)
			if text == "" {
				continue
			}
			plain = plain && !object && !strings.Contains(text, "\n")
			blocks = append(blocks, text)
		}
		if plain && len(blocks) > 0 {
			return "- " + strings.Join(blocks, "\n- ")
		}
		return strings.Join(blocks, "\n\n")
	case []field:
		var blocks []string
		for _, f := range v {
			text := render(f.value, f.key)
			if text == "" {
				continue
			}
			if titleKeys[strings.ToLower(f.key)] && !strings.Contains(text, "\n") {
				text = "**" + text + "**"
			}
			blocks = append(blocks, text)
		}
		return strings.Join(blocks, "\n\n")
	}
	return ""
}

// fenced is code as a Markdown block, its fence longer than any run of
// backticks inside.
func fenced(code string) string {
	fence := "```"
	for strings.Contains(code, fence) {
		fence += "`"
	}
	return fence + "\n" + code + "\n" + fence
}

// split cuts text into parts of at most max characters, at an empty line
// outside a code block where it can, else at a line's end, else anywhere.
func split(text string, max int) []string {
	var parts []string
	for utf8.RuneCountInString(text) > max {
		limit := byteLen(text, max)
		cut := lastBreak(text[:limit])
		parts = append(parts, strings.TrimSpace(text[:cut]))
		text = strings.TrimLeft(text[cut:], "\n")
	}
	if text = strings.TrimSpace(text); text != "" {
		parts = append(parts, text)
	}
	return parts
}

// byteLen is how many bytes text's first n characters are.
func byteLen(text string, n int) int {
	for i := range text {
		if n == 0 {
			return i
		}
		n--
	}
	return len(text)
}

func lastBreak(text string) int {
	empty, line := 0, 0
	inCode := false
	for at := 0; at < len(text); {
		end := strings.IndexByte(text[at:], '\n')
		if end < 0 {
			break
		}
		row := text[at : at+end]
		if strings.HasPrefix(row, "```") {
			inCode = !inCode
		}
		if row == "" && !inCode && at > 0 {
			empty = at
		}
		at += end + 1
		line = at
	}
	switch {
	case empty > 0:
		return empty
	case line > 0:
		return line
	}
	return len(text)
}

// clean trims text and drops control characters and broken bytes, as the
// workspace cleans what is typed; one line unless multiline.
func clean(text string, multiline bool) string {
	text = string(bytes.ToValidUTF8([]byte(text), nil))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			if multiline {
				return r
			}
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, text))
}

// shorten cuts text to max characters, the last one an ellipsis.
func shorten(text string, max int) (string, bool) {
	if utf8.RuneCountInString(text) <= max {
		return text, false
	}
	return strings.TrimSpace(text[:byteLen(text, max-1)]) + "…", true
}
