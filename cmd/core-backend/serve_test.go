package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/health"
)

type lines struct {
	mu   sync.Mutex
	text []string
}

func (l *lines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text = append(l.text, strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (l *lines) has(fragment string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.text {
		if strings.Contains(line, fragment) {
			return true
		}
	}
	return false
}

// slowApp answers GET /slow once release closes, and tells entered when a
// request is in.
func slowApp(entered chan<- struct{}, release <-chan struct{}) *fiber.App {
	app := fiber.New()
	app.Get("/slow", func(c fiber.Ctx) error {
		entered <- struct{}{}
		<-release
		return c.SendString("finished")
	})
	return app
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

// worker is a background loop as shutdown sees it: it runs until its
// context is cancelled, then takes a moment to settle its claim.
func worker(ctx context.Context, settle time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		time.Sleep(settle)
	}()
	return done
}

// On the stop signal: readiness answers 503 at once, the port stops taking
// connections, the request in flight is answered in full (with Connection:
// close), the workers keep running until the requests are done, and serve
// returns only after every worker has stopped.
func TestServeDrainsTheRequestInFlightThenStopsTheWorkers(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	app := slowApp(entered, release)
	ln := listen(t)
	addr := ln.Addr().String()
	signal, stop := context.WithCancel(context.Background())
	defer stop()
	workers, stopWorkers := context.WithCancel(context.Background())
	readiness := health.NewReadiness(nil, health.Options{})
	settled := worker(workers, 50*time.Millisecond)
	var log lines
	served := make(chan error, 1)
	go func() {
		served <- serve(signal, app, ln, shutdownPlan{
			Readiness: readiness, HTTPDrain: 5 * time.Second, Total: 10 * time.Second,
			StopWorkers: stopWorkers, Wait: []stopping{stopped("test worker", settled)},
			Logf: log.logf,
		})
	}()

	type answer struct {
		status int
		body   string
		close  bool
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := http.Get("http://" + addr + "/slow")
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		answered <- answer{status: response.StatusCode, body: string(body), close: response.Close}
	}()
	<-entered

	stop()
	waitFor(t, "readiness to drain", func() bool { return readiness.Draining() })
	waitFor(t, "the port to refuse connections", func() bool {
		conn, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond)
		if err != nil {
			return true
		}
		conn.Close()
		return false
	})
	if workers.Err() != nil {
		t.Fatal("the workers were stopped while a request was in flight")
	}
	select {
	case err := <-served:
		t.Fatalf("serve returned with a request in flight: %v", err)
	default:
	}

	close(release)
	got := <-answered
	if got.err != nil || got.status != http.StatusOK || got.body != "finished" {
		t.Fatalf("request in flight: %+v", got)
	}
	if !got.close {
		t.Fatal("the last answer did not say Connection: close")
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return")
	}
	select {
	case <-settled:
	default:
		t.Fatal("serve returned before the worker had stopped")
	}
	if workers.Err() == nil {
		t.Fatal("the workers were not stopped")
	}
}

// A request still open at the drain deadline is cut off; the workers are
// stopped all the same and serve returns.
func TestServeCutsOffRequestsAtTheDrainDeadline(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	app := slowApp(entered, release)
	ln := listen(t)
	addr := ln.Addr().String()
	signal, stop := context.WithCancel(context.Background())
	workers, stopWorkers := context.WithCancel(context.Background())
	var log lines
	served := make(chan error, 1)
	go func() {
		served <- serve(signal, app, ln, shutdownPlan{
			HTTPDrain: 100 * time.Millisecond, Total: 5 * time.Second,
			StopWorkers: stopWorkers, Wait: []stopping{stopped("test worker", worker(workers, 0))},
			Logf: log.logf,
		})
	}()
	go func() {
		response, err := http.Get("http://" + addr + "/slow")
		if err == nil {
			response.Body.Close()
		}
	}()
	<-entered
	started := time.Now()
	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the drain deadline")
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("serve took %s with a 100ms drain", elapsed)
	}
	if workers.Err() == nil {
		t.Fatal("the workers were not stopped")
	}
	if !log.has("cut off") {
		t.Fatalf("no line about the request cut off: %q", log.text)
	}
}

// A worker that does not stop by the shutdown deadline is named in the log
// and left behind: the process exits before Swarm's SIGKILL.
func TestServeGivesUpOnAWorkerAtTheDeadline(t *testing.T) {
	t.Parallel()
	app := fiber.New()
	ln := listen(t)
	signal, stop := context.WithCancel(context.Background())
	never := make(chan struct{})
	var log lines
	served := make(chan error, 1)
	go func() {
		served <- serve(signal, app, ln, shutdownPlan{
			HTTPDrain: time.Second, Total: 200 * time.Millisecond, StopWorkers: func() {},
			Wait: []stopping{stopped("stuck worker", never)},
			Logf: log.logf,
		})
	}()
	waitFor(t, "the port to answer", func() bool {
		conn, err := net.DialTimeout("tcp4", ln.Addr().String(), 200*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})
	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve waited past its deadline")
	}
	if !log.has("stuck worker") {
		t.Fatalf("the stuck worker is not named: %q", log.text)
	}
}

// A stop signal before serving (during startup) shuts down without
// serving anything.
func TestServeAfterTheSignalServesNothing(t *testing.T) {
	t.Parallel()
	ln := listen(t)
	signal, stop := context.WithCancel(context.Background())
	stop()
	workers, stopWorkers := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(signal, fiber.New(), ln, shutdownPlan{
			HTTPDrain: time.Second, Total: time.Second, StopWorkers: stopWorkers,
			Wait: []stopping{stopped("test worker", worker(workers, 0))}, Logf: func(string, ...any) {},
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return")
	}
	if conn, err := net.DialTimeout("tcp4", ln.Addr().String(), 200*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("the port still takes connections")
	}
}

// SIGTERM (what Docker sends on a deploy or scale down) and SIGINT end the
// context serve watches; the process is not killed.
func TestStopSignalsEndTheServeContext(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		ctx, release := stopSignals()
		if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("%v did not end the context", sig)
		}
		release()
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// What shutdown waits on is asked only after the requests have drained: a
// request answered during the drain may have just started a confirmation
// mail, and the channel asked before that would already be closed.
func TestServeAsksWhatItWaitsOnAfterTheDrain(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	app := slowApp(entered, release)
	ln := listen(t)
	addr := ln.Addr().String()
	signal, stop := context.WithCancel(context.Background())
	answered := make(chan struct{})
	var askedAfterAnswer bool
	served := make(chan error, 1)
	go func() {
		served <- serve(signal, app, ln, shutdownPlan{
			HTTPDrain: 5 * time.Second, Total: 5 * time.Second, StopWorkers: func() {},
			Wait: []stopping{{name: "mails", done: func() <-chan struct{} {
				select {
				case <-answered:
					askedAfterAnswer = true
				default:
				}
				done := make(chan struct{})
				close(done)
				return done
			}}},
			Logf: func(string, ...any) {},
		})
	}()
	go func() {
		response, err := http.Get("http://" + addr + "/slow")
		if err == nil {
			_, _ = io.ReadAll(response.Body)
			response.Body.Close()
		}
	}()
	<-entered
	stop()
	time.Sleep(50 * time.Millisecond)
	close(answered)
	close(release)
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if !askedAfterAnswer {
		t.Fatal("serve asked what it waits on before the request in flight was answered")
	}
}

// The pools close after the workers have stopped, within the shutdown's
// budget: a close that blocks (pgxpool waits for every connection in use)
// is named in the log and left behind, and serve returns by Total.
func TestServeClosesAfterTheWorkersAndGivesUpAtTheDeadline(t *testing.T) {
	t.Parallel()
	ln := listen(t)
	signal, stop := context.WithCancel(context.Background())
	workers, stopWorkers := context.WithCancel(context.Background())
	settled := worker(workers, 50*time.Millisecond)
	var closedAfterWorkers, otherClosed bool
	var log lines
	served := make(chan error, 1)
	go func() {
		served <- serve(signal, fiber.New(), ln, shutdownPlan{
			HTTPDrain: time.Second, Total: 300 * time.Millisecond, StopWorkers: stopWorkers,
			Wait: []stopping{stopped("test worker", settled)},
			Close: []closing{
				{name: "redis", close: func() {
					select {
					case <-settled:
						closedAfterWorkers = true
					default:
					}
				}},
				{name: "stuck pool", close: func() { select {} }},
				{name: "after the stuck one", close: func() { otherClosed = true }},
			},
			Logf: log.logf,
		})
	}()
	waitFor(t, "the port to answer", func() bool {
		conn, err := net.DialTimeout("tcp4", ln.Addr().String(), 200*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})
	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve waited on a close past its deadline")
	}
	if !closedAfterWorkers {
		t.Fatal("a close ran before the workers had stopped")
	}
	if otherClosed {
		t.Fatal("closes ran past the deadline")
	}
	if !log.has("stuck pool") {
		t.Fatalf("the stuck close is not named: %q", log.text)
	}
}

// stdout is the JSON log (docs/observability.md): serving writes no Fiber
// banner there. Not parallel: it swaps os.Stdout.
func TestServeWritesNoStartupBanner(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	defer func() { os.Stdout = stdout }()

	app := fiber.New()
	app.Get("/ping", func(c fiber.Ctx) error { return c.SendString("pong") })
	ln := listen(t)
	addr := ln.Addr().String()
	signal, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- serve(signal, app, ln, shutdownPlan{HTTPDrain: time.Second, Total: 2 * time.Second})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/ping")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not answer: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	os.Stdout = stdout
	write.Close()
	printed, _ := io.ReadAll(read)
	if len(printed) != 0 {
		t.Errorf("serve wrote to stdout:\n%s", printed)
	}
}
