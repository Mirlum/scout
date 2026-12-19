// Package logging is the daemon's real logging sink (§7, D8): structured
// log/slog JSON to a file in the datadir (+ optional stderr). Rule D1 (§6.2):
// the log NEVER contains transcript content — parser errors record only a
// positional offset/hash (redact.ParseError). The privacy canary (§9.2)
// scans EXACTLY the file written by this sink.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Options configures the sink (config.toml [log], §7).
type Options struct {
	// Stderr: in addition to the file, mirrors output to stderr (§7: "log to
	// stderr, rotated log file in the datadir, post-milestone" — rotation
	// occurs after the milestone).
	Stderr bool
	// Level: "debug" | "info" | "warn" | "error". Empty → info.
	Level string
}

// Sink is the open logging sink: Close closes the file
// (the daemon calls it during clean shutdown).
type Sink struct {
	log    *slog.Logger
	closer io.Closer
	path   string
}

// Open opens the logging sink at path (e.g. <datadir>/scout.log):
// it creates the parent directory if missing, opens in APPEND mode with
// user-only permissions (0600 on POSIX; inherits the datadir ACL on Windows),
// and returns a structured JSON *slog.Logger.
func Open(path string, opts Options) (*Sink, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("logging: empty log path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("logging: creating log directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("logging: opening %s: %w", path, err)
	}
	var w io.Writer = f
	if opts.Stderr {
		w = io.MultiWriter(f, os.Stderr)
	}
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: levelOf(opts.Level)})
	return &Sink{
		log:    slog.New(h),
		closer: f,
		path:   path,
	}, nil
}

// Logger returns the sink's *slog.Logger.
func (s *Sink) Logger() *slog.Logger {
	if s == nil || s.log == nil {
		// No sink: discard logger (should not occur in the daemon; prevents
		// nil-deref in test wiring).
		return slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return s.log
}

// Path returns the log file path (the canary sweeps it, §9.2).
func (s *Sink) Path() string { return s.path }

// Close closes the log file (clean shutdown, §7).
func (s *Sink) Close() error {
	if s == nil || s.closer == nil {
		return nil
	}
	return s.closer.Close()
}

func levelOf(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
