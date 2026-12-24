package teamhistory

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// cell is one value of a dump's row.
type cell struct {
	text string
	null bool
}

// table is what is kept of one table of the dump: the wanted columns alone.
type table struct {
	// types are the columns' types as CREATE TABLE names them, lower case,
	// without their length ("timestamp").
	types map[string]string
	rows  []map[string]cell
}

// wanted are the tables and columns read of a dump. Everything else, among
// it passwords, notes about people, votes and files, is dropped while the
// dump is read and never kept.
var wanted = map[string][]string{
	"users":           {"id", "name", "surname", "email"},
	"squads":          {"id", "code"},
	"active_sessions": {"id", "session_name", "created_at", "season", "squad_id"},
	"attendance":      {"id", "student_id", "session_id", "meeting_date", "status", "created_at"},
	"tasks": {"id", "title", "description", "status", "due_date", "assigned_to", "created_at", "module_id",
		"completed_at", "season", "file_path"},
	"courses":        {"id", "title", "description", "created_at"},
	"course_modules": {"id", "course_id", "title", "subtitle", "duration", "start_date", "sort_order"},
	"user_progress":  {"id", "user_id", "module_id", "is_completed", "completed_at"},
	"kaggle_courses": {"id", "course_name", "created_at"},
	"kaggle_lessons": {"id", "course_id", "title", "description", "key_concepts", "syntax_rules", "code_snippets",
		"real_world_examples", "exercises", "sort_order"},
}

// presenceOnly are the columns of which only "there is something" is kept.
var presenceOnly = map[string]bool{"tasks.file_path": true}

// readDump reads the wanted tables of a MariaDB dump as phpMyAdmin and
// mysqldump write one: CREATE TABLE, and INSERT with its column list. No
// error quotes the dump: one names the table, the row's number and the
// column. zones are the session time zones the dump sets, which its
// TIMESTAMP values are written in.
func readDump(src string) (tables map[string]*table, zones []string, err error) {
	s := &scanner{src: src}
	out := map[string]*table{}
	get := func(name string) *table {
		if out[name] == nil {
			out[name] = &table{types: map[string]string{}}
		}
		return out[name]
	}
	for {
		s.space()
		if s.done() {
			break
		}
		start := s.pos
		var err error
		switch strings.ToUpper(s.word()) {
		case "CREATE":
			if name, ok := s.createTable(); ok && wanted[name] != nil {
				err = s.columns(name, get(name))
			}
		case "SET":
			s.zone(s.src[start:])
		case "INSERT":
			if name, ok := s.insertInto(); ok && wanted[name] != nil {
				err = s.insert(name, get(name))
			}
		}
		if err != nil {
			return nil, nil, err
		}
		if err := s.statementEnd(); err != nil {
			return nil, nil, err
		}
	}
	for _, name := range tableNames() {
		t := out[name]
		if t == nil || len(t.types) == 0 {
			return nil, nil, fmt.Errorf("the source has no table %s", name)
		}
		for _, column := range wanted[name] {
			if t.types[column] == "" {
				return nil, nil, fmt.Errorf("the source's table %s has no column %s", name, column)
			}
		}
	}
	return out, s.zones, nil
}

func tableNames() []string {
	names := make([]string, 0, len(wanted))
	for name := range wanted {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

var errUnreadable = errors.New("the source cannot be read: it is no complete MariaDB dump")

type scanner struct {
	src   string
	pos   int
	zones []string
}

// setZone is a dump's SET of its session's time zone: a statement
// (phpMyAdmin) or the content of a /*!40103 … */ comment (mysqldump).
var setZone = regexp.MustCompile(`^(?i:/\*!\d*\s*)?(?i:SET\s+(?:SESSION\s+)?(?:@@session\.)?time_zone)\s*=\s*['"]([^'"]*)['"]`)

// zone keeps the time zone text sets, if it sets one.
func (s *scanner) zone(text string) {
	if found := setZone.FindStringSubmatch(text[:min(len(text), 200)]); found != nil && !slices.Contains(s.zones, found[1]) {
		s.zones = append(s.zones, found[1])
	}
}

func (s *scanner) done() bool { return s.pos >= len(s.src) }

func (s *scanner) peek() byte {
	if s.done() {
		return 0
	}
	return s.src[s.pos]
}

// space skips white space and comments; what a /*! … */ comment holds is
// only session settings, of which the time zone is kept.
func (s *scanner) space() {
	for !s.done() {
		rest := s.src[s.pos:]
		switch {
		case strings.ContainsRune(" \t\r\n", rune(rest[0])):
			s.pos++
		case rest[0] == '#', strings.HasPrefix(rest, "--") && (len(rest) == 2 || strings.ContainsRune(" \t\r\n", rune(rest[2]))):
			s.skipPast("\n")
		case strings.HasPrefix(rest, "/*"):
			s.zone(rest)
			s.skipPast("*/")
		default:
			return
		}
	}
}

func (s *scanner) skipPast(end string) {
	i := strings.Index(s.src[s.pos:], end)
	if i < 0 {
		s.pos = len(s.src)
		return
	}
	s.pos += i + len(end)
}

func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// word reads a bare word; "" when none is next.
func (s *scanner) word() string {
	s.space()
	start := s.pos
	for !s.done() && wordByte(s.src[s.pos]) {
		s.pos++
	}
	return s.src[start:s.pos]
}

// name reads an identifier, in backticks or bare.
func (s *scanner) name() (string, bool) {
	s.space()
	if s.peek() != '`' {
		w := s.word()
		return w, w != ""
	}
	end := strings.IndexByte(s.src[s.pos+1:], '`')
	if end < 0 {
		return "", false
	}
	name := s.src[s.pos+1 : s.pos+1+end]
	s.pos += end + 2
	return name, true
}

// take reads c if it is next.
func (s *scanner) take(c byte) bool {
	s.space()
	if s.peek() != c {
		return false
	}
	s.pos++
	return true
}

// quoted reads a string literal with MariaDB's escapes.
func (s *scanner) quoted() (string, bool) {
	quote := s.src[s.pos]
	var b strings.Builder
	for i := s.pos + 1; i < len(s.src); i++ {
		c := s.src[i]
		switch {
		case c == '\\' && i+1 < len(s.src):
			i++
			switch e := s.src[i]; e {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '0':
				b.WriteByte(0)
			case 'Z':
				b.WriteByte(26)
			case 'b':
				b.WriteByte('\b')
			default:
				b.WriteByte(e)
			}
		case c == quote && i+1 < len(s.src) && s.src[i+1] == quote:
			i++
			b.WriteByte(quote)
		case c == quote:
			s.pos = i + 1
			return b.String(), true
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}

// skipOne passes over one token, a whole string or identifier at once.
func (s *scanner) skipOne() error {
	switch s.peek() {
	case '\'', '"':
		if _, ok := s.quoted(); !ok {
			return errUnreadable
		}
	case '`':
		if _, ok := s.name(); !ok {
			return errUnreadable
		}
	default:
		s.pos++
	}
	return nil
}

// statementEnd passes over the rest of the statement and its semicolon.
func (s *scanner) statementEnd() error {
	for {
		s.space()
		if s.done() || s.take(';') {
			return nil
		}
		if err := s.skipOne(); err != nil {
			return err
		}
	}
}

func (s *scanner) createTable() (string, bool) {
	if !strings.EqualFold(s.word(), "TABLE") {
		return "", false
	}
	at := s.pos
	if strings.EqualFold(s.word(), "IF") {
		s.word()
		s.word()
	} else {
		s.pos = at
	}
	return s.name()
}

func (s *scanner) insertInto() (string, bool) {
	w := s.word()
	if strings.EqualFold(w, "IGNORE") {
		w = s.word()
	}
	if !strings.EqualFold(w, "INTO") {
		return "", false
	}
	return s.name()
}

// columns reads the column types of a CREATE TABLE.
func (s *scanner) columns(name string, t *table) error {
	if !s.take('(') {
		return errUnreadable
	}
	for {
		s.space()
		if s.peek() == '`' {
			column, ok := s.name()
			if !ok {
				return errUnreadable
			}
			if slices.Contains(wanted[name], column) {
				t.types[column] = strings.ToLower(s.word())
			}
		}
		// The rest of the definition, to its comma or the closing
		// parenthesis.
		for depth := 0; ; {
			s.space()
			if s.done() {
				return errUnreadable
			}
			c := s.peek()
			if depth == 0 && c == ',' {
				s.pos++
				break
			}
			if depth == 0 && c == ')' {
				s.pos++
				return nil
			}
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			if err := s.skipOne(); err != nil {
				return err
			}
		}
	}
}

// insert reads the rows of an INSERT with its column list.
func (s *scanner) insert(name string, t *table) error {
	if !s.take('(') {
		return fmt.Errorf("the source's INSERT into %s has no column list", name)
	}
	var columns []string
	for {
		column, ok := s.name()
		if !ok {
			return errUnreadable
		}
		columns = append(columns, column)
		if s.take(')') {
			break
		}
		if !s.take(',') {
			return errUnreadable
		}
	}
	if !strings.EqualFold(s.word(), "VALUES") {
		return errUnreadable
	}
	for {
		number := len(t.rows) + 1
		if !s.take('(') {
			return fmt.Errorf("the source's table %s cannot be read at row %d", name, number)
		}
		row := map[string]cell{}
		for i, column := range columns {
			v, ok := s.value()
			if !ok || !s.take([2]byte{',', ')'}[boolIndex(i == len(columns)-1)]) {
				return fmt.Errorf("the source's table %s cannot be read at row %d, column %s", name, number, column)
			}
			if !slices.Contains(wanted[name], column) {
				continue
			}
			if presenceOnly[name+"."+column] {
				v = presence(v)
			}
			row[column] = v
		}
		t.rows = append(t.rows, row)
		if !s.take(',') {
			return nil
		}
	}
}

func boolIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}

// presence keeps of a value only whether it holds anything.
func presence(v cell) cell {
	if text := strings.TrimSpace(v.text); v.null || text == "" || text == "[]" || text == "null" {
		return cell{}
	}
	return cell{text: "1"}
}

// value reads one value of a row: a string, a number or NULL.
func (s *scanner) value() (cell, bool) {
	s.space()
	switch c := s.peek(); {
	case c == '\'' || c == '"':
		text, ok := s.quoted()
		return cell{text: text}, ok
	case c == '-' || c >= '0' && c <= '9':
		start := s.pos
		s.pos++
		for !s.done() && (wordByte(s.peek()) || s.peek() == '.') {
			s.pos++
		}
		text := s.src[start:s.pos]
		_, err := strconv.ParseFloat(text, 64)
		return cell{text: text}, err == nil
	}
	return cell{null: true}, strings.EqualFold(s.word(), "NULL")
}
