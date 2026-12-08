package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// migrateReport is the migrate command's report: the last line of its
// output, a JSON object.
func migrateReport(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	var line map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &line); err != nil {
		t.Fatalf("last line is no JSON object: %v\n%s", err, out)
	}
	if line["event"] != "migrations" {
		t.Fatalf("last line is not the report:\n%s", out)
	}
	return line
}

func migrateEnv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestMigrateCommandRefusesArguments(t *testing.T) {
	var out bytes.Buffer
	if code := migrateCommand(context.Background(), []string{"down"}, migrateEnv(map[string]string{"DATABASE_URL": "postgres://x"}), &out); code != 2 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if line := migrateReport(t, out.String()); line["ok"] != false || !strings.Contains(line["error"].(string), "usage") {
		t.Fatalf("report %v", line)
	}
}

func TestMigrateCommandNeedsADatabaseAddress(t *testing.T) {
	var out bytes.Buffer
	if code := migrateCommand(context.Background(), nil, migrateEnv(nil), &out); code != 2 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if line := migrateReport(t, out.String()); line["ok"] != false || !strings.Contains(line["error"].(string), "DATABASE_MIGRATIONS_URL") {
		t.Fatalf("report %v", line)
	}
}

func TestMigrateCommandFailsWhenTheDatabaseDoesNotAnswer(t *testing.T) {
	var out bytes.Buffer
	env := migrateEnv(map[string]string{"DATABASE_URL": "postgres://nobody:secret@127.0.0.1:1/none?connect_timeout=1"})
	if code := migrateCommand(context.Background(), nil, env, &out); code != 1 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if line := migrateReport(t, out.String()); line["ok"] != false || strings.Contains(out.String(), "secret") {
		t.Fatalf("report %v\n%s", line, out.String())
	}
}
