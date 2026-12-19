package daemon

// Tests of the lock probe from the CLI (step 5, C1/C2): ProbeLock does NOT
// take the lock — it PROBES it (LOCK_EX|LOCK_NB and release). The PID inside
// the file tells stale (live lock, old sample) from daemon_not_running
// (dead PID or orphan lock).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeLockWithoutFile(t *testing.T) {
	p, err := ProbeLock(filepath.Join(t.TempDir(), "daemon.lock"))
	if err != nil {
		t.Fatalf("ProbeLock without file: %v", err)
	}
	if p.Exists || p.Held || p.HolderPID != 0 {
		t.Fatalf("ProbeLock without file = %+v, want Exists=false, Held=false, HolderPID=0", p)
	}
	if p.Running() {
		t.Fatal("Running()=true without a lock file (C1)")
	}
}

func TestProbeLockOrphan(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.lock")
	// Orphan lock: file WITH a dead PID, lock NOT taken (writeHolder stays as
	// a record after the release, C2).
	if err := os.WriteFile(path, []byte("PID 999999 2026-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := ProbeLock(path)
	if err != nil {
		t.Fatalf("ProbeLock: %v", err)
	}
	if !p.Exists || p.Held {
		t.Fatalf("ProbeLock = %+v, want Exists=true, Held=false", p)
	}
	if p.HolderPID != 999999 {
		t.Fatalf("HolderPID=%d, want 999999", p.HolderPID)
	}
	if p.PIDAlive {
		t.Fatal("PIDAlive=true for a dead PID (999999): the reading cannot tell stale from daemon_not_running (C1)")
	}
	if !strings.Contains(p.ReasonText(), "daemon_not_running") {
		t.Fatalf("ReasonText=%q sin el motivo del contrato (C1)", p.ReasonText())
	}
}

func TestProbeLockHeldByLiveProcess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.lock")
	l, err := acquireLock(path)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	p, err := ProbeLock(path)
	if err != nil {
		t.Fatalf("ProbeLock con lock tomado: %v", err)
	}
	if !p.Held {
		t.Fatalf("ProbeLock with the lock taken = %+v, want Held=true (C2: the kernel releases it on death, a live process owns it)", p)
	}
	if p.HolderPID != os.Getpid() {
		t.Fatalf("HolderPID=%d, want %d (the PID inside the file, §1.4)", p.HolderPID, os.Getpid())
	}
	if !p.PIDAlive {
		t.Fatal("PIDAlive=false for the process of the test itself")
	}
	if p.Running() != true {
		t.Fatal("Running()=false with the lock taken (C1)")
	}
	if !strings.Contains(p.ReasonText(), "daemon alive") {
		t.Fatalf("ReasonText=%q without the live-daemon signal (C1)", p.ReasonText())
	}
	// The probe RELEASES: after the holder releases it, a new acquisition must
	// succeed (ProbeLock NEVER keeps the daemon's lock, C2/D5).
	l.release()
	l2, err := acquireLock(path)
	if err != nil {
		t.Fatalf("ProbeLock left the lock taken (C2): %v", err)
	}
	l2.release()
}

func TestParseHolderPID(t *testing.T) {
	cases := []struct {
		line string
		want int
	}{
		{"PID 1234 2026-01-01T00:00:00Z\n", 1234},
		{"PID 42 2026-12-04T10:00:00+01:00", 42},
		{"", 0},
		{"basura", 0},
		{"PID abc fecha", 0},
	}
	for _, c := range cases {
		if got := parseHolderPID(c.line); got != c.want {
			t.Errorf("parseHolderPID(%q) = %d, want %d", c.line, got, c.want)
		}
	}
}
