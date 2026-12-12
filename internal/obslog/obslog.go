// Package obslog carries core's existing log lines into the JSON log of the
// observability contract (skykit-go obs, docs/observability.md). Core logs
// with the standard log package (log.Printf and *log.Logger, most lines a
// JSON object with an "event" member); once main points that package's
// output at a Bridge, each line becomes one slog record written by obs's
// handler: time, level, msg and service first, then the line's own members
// as they were, unescaped, so a search for "event":"x" still finds it.
//
// A line written with Print and a request's context also gets that
// request's request_id, trace_id and span_id.
package obslog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"time"
)

// Bridge is the standard log package's writer: each line it is given is one
// record of handler (obs.NewLogHandler's).
type Bridge struct{ handler slog.Handler }

// NewBridge returns a Bridge writing to handler.
func NewBridge(handler slog.Handler) *Bridge { return &Bridge{handler: handler} }

// Install makes the standard log package write through a Bridge to handler,
// without its own date prefix (the record has the time).
func Install(handler slog.Handler) *Bridge {
	b := NewBridge(handler)
	log.SetFlags(0)
	log.SetPrefix("")
	log.SetOutput(b)
	return b
}

// Write writes p, one line of the log package, as a record without a
// request's context.
func (b *Bridge) Write(p []byte) (int, error) {
	b.write(context.Background(), string(p))
	return len(p), nil
}

func (b *Bridge) write(ctx context.Context, line string) {
	b.writeAt(ctx, slog.LevelDebug, line)
}

// writeAt writes line at its own level, raised to least when lower.
func (b *Bridge) writeAt(ctx context.Context, least slog.Level, line string) {
	line = strings.TrimRight(line, "\n")
	r := record(line)
	if r.Level < least {
		r.Level = least
	}
	if !b.handler.Enabled(ctx, r.Level) {
		return
	}
	_ = b.handler.Handle(ctx, r)
}

// Print writes line to logger. Through a Bridge (core's default logger once
// main installed it) the record carries ctx's request and trace ids; to any
// other writer (a test's buffer) the line goes as it is.
func Print(ctx context.Context, logger *log.Logger, line string) {
	if logger == nil {
		return
	}
	if b, ok := logger.Writer().(*Bridge); ok {
		b.write(ctx, line)
		return
	}
	logger.Print(line)
}

// Log is Print at level at least (the line's own level when higher): a
// 5xx's "http error" line is an error. To any other writer the line goes as
// it is.
func Log(ctx context.Context, logger *log.Logger, level slog.Level, line string) {
	if logger == nil {
		return
	}
	if b, ok := logger.Writer().(*Bridge); ok {
		b.writeAt(ctx, level, line)
		return
	}
	logger.Print(line)
}

// exit ends the process; a test replaces it.
var exit = os.Exit

// Fatal is log.Fatal at error: through the default logger's Bridge the line
// is an error record (log.Fatal's would be info), then the process exits
// with 1. Without a Bridge it is log.Fatal.
func Fatal(v ...any) { fatal(fmt.Sprint(v...)) }

// Fatalf is Fatal of fmt.Sprintf(format, v...).
func Fatalf(format string, v ...any) { fatal(fmt.Sprintf(format, v...)) }

func fatal(line string) {
	Log(context.Background(), log.Default(), slog.LevelError, line)
	exit(1)
}

// reserved are the members the handler writes itself; a line's own member
// of that name keeps its value under line_<name>.
var reserved = map[string]bool{slog.TimeKey: true, slog.LevelKey: true, slog.MessageKey: true, "service": true}

// record is line as a record: a JSON object with a string "event" gives its
// members, msg is the event and a "level" member of debug, info, warn or
// error is the level; any other line is msg at info, or at error or warn
// when it starts with ERROR or WARN (core's text convention).
func record(line string) slog.Record {
	if r, ok := objectRecord(line); ok {
		return r
	}
	level := slog.LevelInfo
	switch {
	case strings.HasPrefix(line, "ERROR ") || strings.HasPrefix(line, "ERROR:"):
		level = slog.LevelError
	case strings.HasPrefix(line, "WARN ") || strings.HasPrefix(line, "WARN:") || strings.HasPrefix(line, "WARNING ") || strings.HasPrefix(line, "WARNING:"):
		level = slog.LevelWarn
	}
	return slog.NewRecord(time.Now(), level, line, 0)
}

func objectRecord(line string) (slog.Record, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") {
		return slog.Record{}, false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return slog.Record{}, false
	}
	var (
		attrs []slog.Attr
		event string
		level = slog.LevelInfo
	)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return slog.Record{}, false
		}
		key, ok := tok.(string)
		if !ok {
			return slog.Record{}, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return slog.Record{}, false
		}
		var text string
		isString := json.Unmarshal(raw, &text) == nil
		switch {
		case key == "event" && isString:
			event = text
		case key == slog.LevelKey && isString:
			if l, ok := levelOf(text); ok {
				level = l
				continue
			}
		}
		if reserved[key] {
			key = "line_" + key
		}
		if isString {
			attrs = append(attrs, slog.String(key, text))
		} else {
			attrs = append(attrs, slog.Any(key, compact(raw)))
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return slog.Record{}, false
	}
	if _, err := dec.Token(); err != io.EOF || event == "" {
		return slog.Record{}, false
	}
	r := slog.NewRecord(time.Now(), level, event, 0)
	r.AddAttrs(attrs...)
	return r, true
}

func levelOf(text string) (slog.Level, bool) {
	switch text {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	}
	return 0, false
}

// compact is raw without insignificant space, written as it is (a
// json.Marshaler).
func compact(raw json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return raw
	}
	return b.Bytes()
}

// Printf is Print of fmt.Sprintf(format, args...).
func Printf(ctx context.Context, logger *log.Logger, format string, args ...any) {
	Print(ctx, logger, fmt.Sprintf(format, args...))
}
