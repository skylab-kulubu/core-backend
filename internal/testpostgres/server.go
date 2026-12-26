package testpostgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// server is a PostgreSQL server this test process creates databases on. go
// test runs each package in a process of its own, so a package has one (two
// only when a test changes ServerEnv or ImageEnv).
type server struct {
	url *url.URL
	// admin creates and drops the databases. One of its connections stays
	// open, named template: see dropAbandoned.
	admin *pgxpool.Pool
	// template is the name of the database StartMigrated copies.
	template string
	// migrated creates and migrates template on its first call and returns
	// its name.
	migrated func() (string, error)
	// stdin is the container's life line (see startContainer); kept here so
	// that it is not collected, and so closed, while the tests run.
	stdin io.Closer
}

// errNoDocker is a machine without Docker, or with Docker not running: the
// tests skip. A server that does not start where Docker runs fails them.
var errNoDocker = errors.New("docker not available")

var (
	servers   sync.Map // of the ServerEnv and image() values to func() (*server, error)
	databases atomic.Int64
)

// sharedServer is the process's server, opened by the first caller.
func sharedServer(t testing.TB) *server {
	t.Helper()
	serverURL, img := os.Getenv(ServerEnv), image()
	open, _ := servers.LoadOrStore([2]string{serverURL, img}, sync.OnceValues(func() (*server, error) {
		if serverURL != "" {
			return openServer(context.Background(), serverURL)
		}
		return startContainer(img)
	}))
	s, err := open.(func() (*server, error))()
	if errors.Is(err, errNoDocker) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// startContainer launches a server in a container. No test owns it, so no
// t.Cleanup can stop it: its main process is a cat on this process's pipe
// instead, and ends when this process does. --rm then removes the container
// and its volumes.
func startContainer(img string) (*server, error) {
	// The server's version, so it fails when no daemon answers too.
	if err := exec.Command("docker", "version", "--format", "{{.Server.Version}}").Run(); err != nil {
		return nil, errNoDocker
	}
	name := fmt.Sprintf("core-postgres-test-%d", time.Now().UnixNano())
	// The image declares a VOLUME (PostgreSQL 17: /var/lib/postgresql/data,
	// 18: /var/lib/postgresql). A tmpfs on each of the two paths covers
	// whichever it is, so the data stays in memory. PGDATA is spelled out
	// because PostgreSQL 18's image keeps its data elsewhere by default
	// (/var/lib/postgresql/18/docker). max_wal_size keeps the log of the
	// databases' copies small; max_connections is CI's.
	cmd := exec.Command("docker", "run", "-i", "--rm", "--name", name,
		"--tmpfs", "/var/lib/postgresql",
		"--tmpfs", "/var/lib/postgresql/data",
		"-e", "PGDATA=/var/lib/postgresql/data",
		"-e", "POSTGRES_PASSWORD=postgres",
		"-p", "127.0.0.1::5432",
		img,
		"sh", "-c", "docker-entrypoint.sh postgres -c max_connections=500 -c max_wal_size=128MB 2>&1 & exec cat",
	)
	var output logTail
	cmd.Stdout, cmd.Stderr = &output, &output
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("docker run postgres: %w", err)
	}
	// running ends when docker run does: before the server answers, that is
	// a container that could not start.
	running, stopped := context.WithCancelCause(context.Background())
	go func() {
		err := cmd.Wait()
		stopped(fmt.Errorf("docker run postgres ended: %v", err))
	}()
	fail := func(err error) (*server, error) {
		if running.Err() != nil {
			err = context.Cause(running)
		}
		_ = stdin.Close()
		return nil, fmt.Errorf("%w\n%s", err, output.String())
	}

	// The wait covers pulling the image, which docker run does first.
	portCtx, cancelPort := context.WithTimeout(running, 3*time.Minute)
	defer cancelPort()
	hostport, err := waitForPublishedPort(portCtx, 100*time.Millisecond, func() ([]byte, error) {
		return exec.Command("docker", "port", name, "5432/tcp").CombinedOutput()
	})
	if err != nil {
		return fail(err)
	}
	s, err := openServer(running, fmt.Sprintf("postgres://postgres:postgres@%s/postgres?sslmode=disable", hostport))
	if err != nil {
		return fail(err)
	}
	s.stdin = stdin
	return s, nil
}

// openServer connects to the server at serverURL, waiting until it answers.
func openServer(ctx context.Context, serverURL string) (*server, error) {
	dsn, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ServerEnv, err)
	}
	config, err := pgxpool.ParseConfig(serverURL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ServerEnv, err)
	}
	s := &server{url: dsn, template: fmt.Sprintf("coretemplate_%d_%d", os.Getpid(), time.Now().UnixNano())}
	config.MinConns = 1
	config.ConnConfig.RuntimeParams["application_name"] = s.template
	if s.admin, err = pgxpool.NewWithConfig(context.Background(), config); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err = s.admin.Ping(ctx); err == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			s.admin.Close()
			return nil, fmt.Errorf("postgres never became ready: %w", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.migrated = sync.OnceValues(s.migrateTemplate)
	return s, nil
}

func (s *server) migrateTemplate() (string, error) {
	ctx := context.Background()
	s.dropAbandoned(ctx)
	if _, err := s.admin.Exec(ctx, "CREATE DATABASE "+s.template); err != nil {
		return "", err
	}
	pool, err := pgxpool.New(ctx, s.urlOf(s.template))
	if err != nil {
		return "", err
	}
	err = migrate.Apply(ctx, pool)
	pool.Close()
	if err != nil {
		return "", err
	}
	// Nobody connects to it again: a test cannot change what the next one
	// copies, and CREATE DATABASE needs a template without sessions.
	_, err = s.admin.Exec(ctx, "ALTER DATABASE "+s.template+" ALLOW_CONNECTIONS false")
	return s.template, err
}

// dropAbandoned drops the templates of test processes that ended, on a server
// that outlives them: a process has no last moment to drop its own in, but
// its admin connection, which carries the template's name, ends with it.
func (s *server) dropAbandoned(ctx context.Context) {
	rows, err := s.admin.Query(ctx, `
		SELECT datname FROM pg_database
		WHERE datname LIKE 'coretemplate\_%'
		  AND datname NOT IN (SELECT application_name FROM pg_stat_activity)`)
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, name := range names {
		// Another process may be dropping it too.
		_, _ = s.admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize())
	}
}

func (s *server) urlOf(database string) string {
	dsn := *s.url
	dsn.Path = "/" + database
	return dsn.String()
}

// create makes t a database that is a copy of template and opens it; Cleanup
// closes the pool and drops the database, ending any connection the test left
// open.
func (s *server) create(t testing.TB, template string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	// Unique on a server several test processes share.
	name := fmt.Sprintf("coretest_%d_%d", os.Getpid(), databases.Add(1))
	if _, err := s.admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+template); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := s.admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})
	pool, err := pgxpool.New(ctx, s.urlOf(name))
	if err == nil {
		err = pool.Ping(ctx)
	}
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// logTail keeps the end of what docker run and the server in it wrote, to say
// why a server did not start.
type logTail struct {
	mu  sync.Mutex
	end []byte
}

func (l *logTail) Write(p []byte) (int, error) {
	const keep = 4 << 10
	l.mu.Lock()
	defer l.mu.Unlock()
	l.end = append(l.end, p...)
	l.end = l.end[max(0, len(l.end)-keep):]
	return len(p), nil
}

func (l *logTail) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(string(l.end))
}
