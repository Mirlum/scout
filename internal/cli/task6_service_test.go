package cli

// Task 6 (revision): `service status` propagates the lock probe's error — an
// UNREADABLE lock is reported as "lock probe not available" (the SAME
// honesty as doctor/status via daemonStatusFrom), not as "daemon down":
// without the propagated error, `sal, _ :=` discarded it and the daemon's
// state came out as down with an empty/ambiguous probe reason.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
)

// TestServiceStatusProbeUnavailable (Task 6 revision): with an
// UNPROBABLE lock (a DIRECTORY where the lockfile goes: ReadFile/OpenFile
// fail without IsNotExist → ProbeLock returns an error, lock_probe.go), the
// daemon line of service status says "lock probe not available" — it never
// claims "down" nor "alive" (honest reporting, ADR-0008).
func TestServiceStatusProbeUnavailable(t *testing.T) {
	tmp := isolateInstallEnv(t)
	ps := paths.PathSet{
		Datadir:    tmp,
		Buffer:     filepath.Join(tmp, "buffer.db"),
		DaemonLock: filepath.Join(tmp, "daemon.lock"),
	}
	if err := os.MkdirAll(ps.DaemonLock, 0o755); err != nil {
		t.Fatal(err)
	}
	v := runServiceStatus(ps, config.Defaults())
	if v.Daemon.Running {
		t.Fatalf("inconclusive probe reported as alive: %+v", v.Daemon)
	}
	if !strings.Contains(v.Daemon.Reason, "lock probe not available") {
		t.Fatalf("the unreadable lock is not reported as probe unavailable:\n%s", v.Daemon.Reason)
	}
	if strings.Contains(v.Daemon.Reason, "daemon_not_running") {
		t.Fatalf("the unreadable lock is reported as a down daemon (must be probe unavailable):\n%s", v.Daemon.Reason)
	}
	// The check's state is WARN (doctor uses WARN for the failed probe:
	// honesty consistency between commands).
	if st := serviceDaemonState(v); st != CheckWARN {
		t.Fatalf("check state with probe unavailable = %v (want WARN)", st)
	}
	// The table renders the honest reason.
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	renderServiceStatus(f, v, false)
	b, _ := os.ReadFile(f.Name())
	if out := string(b); !strings.Contains(out, "lock probe not available") {
		t.Fatalf("service status table without the honest reason:\n%s", out)
	}
}
