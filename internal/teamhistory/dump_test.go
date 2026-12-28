package teamhistory

import (
	"strings"
	"testing"
)

func TestReadDumpKeepsOnlyTheWantedColumns(t *testing.T) {
	t.Parallel()
	tables, zones, err := readDump(fakeDump(`INSERT INTO users (id, name, email, password) VALUES
(1, 'It\'s; (a) ''name''', 'bir@example.test', 'gizli-parola'), -- a comment; with a quote '
(2, "x", 'iki@example.test', NULL);
INSERT INTO ` + "`tasks` (`id`, `title`, `description`, `due_date`, `file_path`, `assigned_to`)" + ` VALUES
(7, 'Başlık', 'satır\r\niki \\ ters', '2025-11-02', '["gizli-dosya.pdf"]', 1), (8, 'B', '', NULL, '[]', 2);
INSERT INTO votes (id, note) VALUES (1, 'gizli-oy;');
`))
	if err != nil {
		t.Fatal(err)
	}
	users := tables["users"].rows
	if len(users) != 2 || users[0]["email"].text != "bir@example.test" || len(users[0]) != 3 || users[0]["name"].text != "It's; (a) 'name'" {
		t.Fatalf("users: %+v", users)
	}
	tasks := tables["tasks"].rows
	if tasks[0]["description"].text != "satır\r\niki \\ ters" || tasks[0]["file_path"].text != "1" || tasks[1]["file_path"].text != "" || !tasks[1]["due_date"].null {
		t.Fatalf("tasks: %+v", tasks)
	}
	if tables["tasks"].types["due_date"] != "date" || tables["active_sessions"].types["created_at"] != "timestamp" {
		t.Fatalf("types: %+v", tables["tasks"].types)
	}
	if len(zones) != 1 || zones[0] != "+00:00" {
		t.Fatalf("zones: %q", zones)
	}
	if _, kept := tables["votes"]; kept {
		t.Fatal("a table nobody asked for was kept")
	}
}

// An error names the table, the row and the column, never what is in them.
func TestReadDumpErrorsQuoteNothing(t *testing.T) {
	t.Parallel()
	for name, src := range map[string]string{
		"cut off":          fakeDump(`INSERT INTO users (id, email) VALUES (1, 'gizli@example.test`),
		"a function":       fakeDump(`INSERT INTO users (id, email) VALUES (1, gizli('x'));`),
		"no column list":   fakeDump(`INSERT INTO users VALUES (1, 'gizli@example.test');`),
		"too many values":  fakeDump(`INSERT INTO users (id, email) VALUES (1, 'gizli@example.test', 'gizli');`),
		"a missing table":  strings.Replace(fakeDump(""), "CREATE TABLE `attendance`", "CREATE TABLE `gizli`", 1),
		"a missing column": strings.Replace(fakeDump(""), "`email`", "`gizli`", 1),
		"empty":            "",
	} {
		_, _, err := readDump(src)
		if err == nil || strings.Contains(err.Error(), "gizli") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMarkdown(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		``:               `  `,
		`düz metin`:      `düz metin`,
		`null`:           ``,
		`["bir", "iki"]`: "- bir\n- iki",
		`"tek"`:          `tek`,
		`[{"title": "A", "code": "x = 1\n  y", "output": 3}, "son"]`: "**A**\n\n```\nx = 1\n  y\n```\n\n3\n\nson",
		`{"z": "önce", "a": ["b"]}`:                                  "önce\n\n- b",
		`{"code": "` + "```" + `"}`:                                  "````\n```\n````",
	} {
		if got := markdown(raw, "exercises"); got != strings.TrimSpace(want) {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

func TestMarkdownOfAColumnOfCode(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`["def __init__(self):\n    # yorum"]`, "def __init__(self):\n    # yorum"} {
		if got := markdown(raw, "code_snippets"); got != "```\ndef __init__(self):\n    # yorum\n```" {
			t.Errorf("%q", got)
		}
	}
}

func TestSplit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		max  int
		want []string
	}{
		{"kısa", 10, []string{"kısa"}},
		{"bir\n\niki\n\nüç", 10, []string{"bir\n\niki", "üç"}},
		{"bir\niki\nüç", 5, []string{"bir", "iki", "üç"}},
		{"şşşşşş", 4, []string{"şşşş", "şş"}},
		{"a\n\n```\nb\n\nc\n```", 12, []string{"a", "```\nb\n\nc\n```"}},
	} {
		got := split(c.text, c.max)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%q: %q", c.text, got)
		}
	}
}
