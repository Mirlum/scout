// The daemon lock at the OS level (§1.4, C2): flock on POSIX / LockFileEx on
// Windows over <datadir>/daemon.lock, with the PID + date INSIDE the file.
// Blocking the SQLite is FORBIDDEN (C2): in WAL an exclusive lock would
// prevent the concurrent reads of the CLI (violates D5). The kernel releases
// the lock when the process dies (crash-safe, no orphans); the PID of the
// file lets `status` (step 5) tell daemon_not_running (dead PID or orphan
// lock) from stale (live lock but an old sample).
package daemon

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// ErrDaemonEnUso is the clear error when the lock is already taken (§1.4
// "coexistence": one daemon per user; a second `watch` fails with a clear
// message and suggests `status`).
var ErrDaemonEnUso = errors.New("daemon: another daemon already owns the lock")

// timeNowUTC: the date inside the lock (§1.4: PID + date).
func timeNowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// daemonLock is the lock taken: closing the file releases the lock (and the
// kernel releases it even if the process dies without closing it).
type daemonLock struct {
	f    *os.File
	path string
}

// acquireLock takes the exclusive lock without blocking (LOCK_NB /
// FAIL_IMMEDIATELY). On success it writes the PID + date inside the file
// (§1.4).
func acquireLock(path string) (*daemonLock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("daemon: opening lock %s: %w", path, err)
	}
	if err := lockExclusive(f); err != nil {
		holder := readHolder(path)
		f.Close()
		return nil, fmt.Errorf("%w: %s is held by PID %s — run `scout status` or stop that process (C2: the lock belongs to the file, NEVER to the SQLite)",
			ErrDaemonEnUso, path, holder)
	}
	if err := writeHolder(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("daemon: writing the PID in %s: %w", path, err)
	}
	return &daemonLock{f: f, path: path}, nil
}

// readHolder reads the PID of the lock file's holder (best-effort; for the
// error message and for `status`, C2).
func readHolder(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "unknown"
	}
	line := strings.TrimSpace(string(b))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" {
		return "unknown"
	}
	return line
}

// writeHolder writes the holder inside the file (§1.4 + Task 6 req 2):
// "PID <pid> <date> ct=<create_time_ms>". The create_time of the OWN process
// (gopsutil Process.CreateTime) lets the holder validation (lock_probe.go)
// tell the real daemon from a PID reused by another program: if the live
// process was not created at the recorded time, the lock is an orphan even
// though the PID is alive. If gopsutil does not give the time (rare), the
// format stays PID + date and the validation falls back to the name/exe
// (compatible with the locks written by previous versions).
func writeHolder(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	if ct := selfCreateMS(); ct > 0 {
		_, err := fmt.Fprintf(f, "PID %d %s ct=%d\n", os.Getpid(), timeNowUTC(), ct)
		return err
	}
	_, err := fmt.Fprintf(f, "PID %d %s\n", os.Getpid(), timeNowUTC())
	return err
}

// selfCreateMS is the creation time of the current process in epoch ms
// (gopsutil v4, already in the tree for the process corroboration D3/A2);
// 0 = not available (fallback to the PID + date format).
func selfCreateMS() int64 {
	p, err := gopsprocess.NewProcess(int32(os.Getpid()))
	if err != nil {
		return 0
	}
	ct, err := p.CreateTime()
	if err != nil || ct <= 0 {
		return 0
	}
	return ct
}

// parseHolder extracts the PID and the create_time of "PID <pid> <date>
// [ct=<ms>]" (writeHolder). pid 0 = unreadable format. create_time 0 = the
// old format (without ct=): the validation skips the time comparison
// (compatibility).
func parseHolder(line string) (pid int, createMS int64) {
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != "PID" {
		return 0, 0
	}
	p, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0
	}
	for _, f := range fields[2:] {
		if v, ok := strings.CutPrefix(f, "ct="); ok {
			if ms, e := strconv.ParseInt(v, 10, 64); e == nil && ms > 0 {
				createMS = ms
			}
		}
	}
	return p, createMS
}

// release releases the lock (the file is NOT deleted: the PID inside stays
// as a record for status; the kernel lock is already released on close).
func (l *daemonLock) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	return l.f.Close()
}
