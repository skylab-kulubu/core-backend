package migrate

import (
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/skylab-kulubu/core-backend/db"
)

// lockTimeoutSince is the newest migration that was merged before this check:
// every later .up.sql and .down.sql sets lock_timeout (SET LOCAL lock_timeout
// = '5s';) before it takes a lock, so an ALTER TABLE queued behind a long
// transaction fails fast and core starts again, instead of holding every read
// and write of the table behind it while it waits. The files up to this
// version were applied as they are and stay so.
const lockTimeoutSince = 20261206160000

var setsLockTimeout = regexp.MustCompile(`(?i)\bSET\s+(LOCAL\s+)?lock_timeout\b`)

// withoutLockTimeout names the files of fsys's migrations directory, ending in
// suffix and newer than since, whose SQL (comments left out) does not set
// lock_timeout.
func withoutLockTimeout(fsys fs.FS, suffix string, since int64) ([]string, error) {
	files, err := list(fsys, suffix)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files {
		if f.version <= since {
			continue
		}
		b, err := fs.ReadFile(fsys, "migrations/"+f.name)
		if err != nil {
			return nil, err
		}
		var sql strings.Builder
		for _, line := range strings.Split(string(b), "\n") {
			if i := strings.Index(line, "--"); i >= 0 {
				line = line[:i]
			}
			sql.WriteString(line)
			sql.WriteString("\n")
		}
		if !setsLockTimeout.MatchString(sql.String()) {
			out = append(out, f.name)
		}
	}
	return out, nil
}

func TestNewMigrationsSetLockTimeout(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fsys   fs.FS
		suffix string
	}{{db.UpSQL, ".up.sql"}, {db.DownSQL, ".down.sql"}} {
		missing, err := withoutLockTimeout(c.fsys, c.suffix, lockTimeoutSince)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range missing {
			// A concurrent index's file is that one statement, outside a
			// transaction, so it cannot set it; nor does it need it: neither
			// building nor dropping one that way holds up a read or a write.
			version, err := strconv.ParseInt(strings.SplitN(name, "_", 2)[0], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if _, concurrent := concurrentIndexes[version]; concurrent {
				continue
			}
			t.Errorf("%s does not set lock_timeout: start it with SET LOCAL lock_timeout = '5s';", name)
		}
	}
}

func TestWithoutLockTimeout(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"migrations/20261206160000_old.up.sql":       {Data: []byte("ALTER TABLE users ADD COLUMN a INT;")},
		"migrations/20261207120000_set.up.sql":       {Data: []byte("SET LOCAL lock_timeout = '5s';\nALTER TABLE users ADD COLUMN b INT;")},
		"migrations/20261207130000_session.up.sql":   {Data: []byte("set lock_timeout to '5s';\nALTER TABLE users ADD COLUMN c INT;")},
		"migrations/20261207140000_missing.up.sql":   {Data: []byte("ALTER TABLE users ADD COLUMN d INT;")},
		"migrations/20261207150000_commented.up.sql": {Data: []byte("-- SET LOCAL lock_timeout = '5s';\nALTER TABLE users ADD COLUMN e INT;")},
	}
	got, err := withoutLockTimeout(fsys, ".up.sql", 20261206160000)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"20261207140000_missing.up.sql", "20261207150000_commented.up.sql"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}
