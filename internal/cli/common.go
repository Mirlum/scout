package cli

// Shared helpers for the status/doctor/export/watch commands (§7):
// path resolution + config loading with the persistent --config flag,
// TTY detection (input for the unique color mechanism, color.go) and the
// exit code 3 sentinel (§7: "3 not installed/partial/persistent UNKNOWN").

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/redact"
	"github.com/spf13/cobra"
)

// ErrExit3 is the exit code 3 sentinel (§7): it is handled by cmd/scout
// (main) — the report was already printed by the command; the error is NOT
// printed again. status/doctor return it when there is persistent UNKNOWN or
// critical pending items, and status on a host with nothing installed.
var ErrExit3 = errors.New("cli: persistent UNKNOWN / critical pending items (§7: exit 3)")

// resolvePathsAndConfig resolves the PathSet of the real environment and
// loads the config (D8) with the root persistent --config flag (or the
// standard lookup in <configdir>).
func resolvePathsAndConfig(cmd *cobra.Command) (paths.PathSet, config.Config, error) {
	ps, err := paths.Default()
	if err != nil {
		return paths.PathSet{}, config.Config{}, fmt.Errorf("resolving user paths: %w", err)
	}
	cfgPath, _ := cmd.Flags().GetString("config")
	if strings.TrimSpace(cfgPath) == "" {
		cfgPath, _ = config.FindFile(ps.ConfigDir)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return paths.PathSet{}, config.Config{}, err // D8: invalid config → clear error, never silent defaults
	}
	return ps, cfg, nil
}

// isTTY reports whether the writer is a terminal (input for the auto mode of
// the color, color.go; §7: "no color if pipe").
func isTTY(f *os.File) bool {
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}

// fileExists reports whether it exists and is NOT a directory.
func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// bufferSize returns the size of the buffer in bytes (0 = does not exist).
func bufferSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// bufferSidecars reports the existence of the buffer's -wal/-shm (§5 WAL).
func bufferSidecars(path string) (wal, shm bool) {
	return fileExists(path + "-wal"), fileExists(path + "-shm")
}

// readableFile: does the file exist and is it readable? (active doctor checks).
func readableFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// readableDir: does the directory exist and is it listable?
func readableDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return err
}

// probeWritableFile: a temporary file INSIDE dir (the datadir belongs to
// scout itself, principle 1 — never write outside) to verify real write
// permissions.
func probeWritableFile(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	probe := filepath.Join(dir, ".doctor-write-probe")
	if err := os.WriteFile(probe, []byte("doctor"), 0o600); err != nil {
		return err
	}
	return os.Remove(probe)
}

// Alias wrappers (doctor reuses the primitives of other packages without
// duplicating semantics):
var errNoKey = redact.ErrNoKey // "hash.key does not exist yet" (redact §6.2)

func redactLoad(path string) (*redact.Key, error) { return redact.Load(path) }

func pathsExpand(p string) (string, error) { return paths.Expand(p) }

func joinPath(dir, name string) string { return filepath.Join(dir, name) }

func baseNameOf(p string) string { return filepath.Base(p) }
