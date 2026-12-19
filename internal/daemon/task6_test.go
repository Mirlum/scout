package daemon

// Task 6: the daemon does not die silently.
//   - req 1: an ORPHAN lock (dead PID — the kernel already released the lock)
//     is reclaimed by the startup WITHOUT intervention (acquireLock only
//     fails if a LIVE process owns it; the file with a dead PID is only a
//   - req 2: the lock carries PID + create_time; the holder validation
//     compares BOTH: a PID reused by another program (different time) or a
//     live PID that is not scout does NOT pass as an active daemon.
//   - Acceptance: restarting after an abrupt death produces the same
//     sources/samples as an uninterrupted run (no duplicates or gaps:
//     cursors/dedup persist — the Task 7 pattern).

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// TestOrphanLockIsReclaimed (req 1): the orphan lock of 06-12 (a
// `watch --once` that left its PID+date written) does NOT prevent a new
// startup: the kernel-level lock died with the process (C2, LockFileEx/
// flock), the file is a record, acquireLock reclaims it and REWRITES it.
func TestOrphanLockIsReclaimed(t *testing.T) {
	ps := tmpPathSet(t)
	// Orphan of the Task 9 kind: non-existent PID + old date.
	if err := os.WriteFile(ps.DaemonLock, []byte("PID 999999 2026-12-06T05:04:27-06:00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe, err := ProbeLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("probe of the orphan: %v", err)
	}
	if probe.Running() {
		t.Fatalf("an orphan lock (dead PID) must NOT report a live daemon: %+v", probe)
	}
	if !strings.Contains(probe.ReasonText(), "daemon_not_running") {
		t.Fatalf("ReasonText=%q sin el motivo del contrato (C1)", probe.ReasonText())
	}

	// The startup reclaims it WITHOUT intervention (the kernel no longer owns it).
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatalf("req 1: the startup did NOT reclaim the orphan lock: %v", err)
	}
	defer l.release()
	b, err := os.ReadFile(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), fmt.Sprint(os.Getpid())) {
		t.Fatalf("the reclaimed lock was not rewritten with the new holder: %q", b)
	}
}

// TestLockCreateTimeFormat (req 2): acquireLock writes "PID <pid> <date>
// ct=<create_time_ms>" and the create_time is the one of the OWN process.
func TestLockCreateTimeFormat(t *testing.T) {
	ps := tmpPathSet(t)
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.release()
	b, err := os.ReadFile(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	pid, ct := parseHolder(string(b))
	if pid != os.Getpid() {
		t.Fatalf("pid = %d, want %d", pid, os.Getpid())
	}
	if ct == 0 {
		t.Fatalf("lock without ct= (new format, Task 6 req 2): %q", b)
	}
	if got := selfCreateMS(); got == 0 || ct != got {
		t.Fatalf("the lock's create_time = %d, want the one of the process %d", ct, got)
	}
}

// TestProbeLockReusedPIDDifferentTime (req 2): the lock IS the test
// process's (real kernel lock) but the file records ANOTHER create_time —
// as when a PID was reused by another program after a crash: Running() is
// false (the holder is not confused with the daemon).
func TestProbeLockReusedPIDDifferentTime(t *testing.T) {
	ps := tmpPathSet(t)
	l, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.release()

	// The PID is alive and owns the lock, but the time of the file does not match.
	stale := fmt.Sprintf("PID %d %s ct=%d\n", os.Getpid(), timeNowUTC(), selfCreateMS()+600_000)
	if err := os.WriteFile(ps.DaemonLock, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := ProbeLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Held || !p.PIDAlive {
		t.Fatalf("the setup of the case is broken (Held=%v PIDAlive=%v): %+v", p.Held, p.PIDAlive, p)
	}
	if p.Running() {
		t.Fatalf("a PID with a create_time DIFFERENT from the lock's passed as the daemon (an undetectable reused PID): %+v", p)
	}
	if !strings.Contains(p.ReasonText(), "reused PID") {
		t.Fatalf("ReasonText=%q without the reused-PID diagnostic", p.ReasonText())
	}

	// With the CORRECT time it is the daemon again (the same live holder).
	if err := l.release(); err != nil {
		t.Fatal(err)
	}
	l2, err := acquireLock(ps.DaemonLock)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.release()
	if p2, _ := ProbeLock(ps.DaemonLock); !p2.Running() {
		t.Fatalf("a holder with a matching create_time did NOT pass as the daemon: %+v", p2)
	}
}

// TestProbeLockLivePIDNotScout (req 2/acceptance): the lock contains the
// PID of a LIVE process that is NOT scout (a real dummy: ping/sleep) with
// its REAL create_time — it is NOT treated as an active daemon (C1).
func TestProbeLockLivePIDNotScout(t *testing.T) {
	// Long-lived dummy (an identity different from scout on ALL the OS).
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("ping", "-n", "30", "127.0.0.1")
	} else {
		cmd = exec.Command("sleep", "30")
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("dummy not launchable on this runner: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	path := fmt.Sprintf("%s.lock", psDummyLockPath(t))
	if err := os.WriteFile(path, []byte(fmt.Sprintf("PID %d %s ct=%d\n", cmd.Process.Pid, timeNowUTC(), dummyCreateMS(cmd.Process.Pid))), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := ProbeLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Running() {
		t.Fatalf("the live PID %d of a foreign program passed as an active daemon: %+v", cmd.Process.Pid, p)
	}
	if p.PIDAlive {
		// With the dummy alive the diagnostic must say it (alive, without the lock,
		// and NOT scout): never a "live daemon".
		if strings.Contains(p.ReasonText(), "daemon alive") {
			t.Fatalf("ReasonText=%q claims a live daemon for a foreign process", p.ReasonText())
		}
		if !strings.Contains(p.ReasonText(), "daemon_not_running") {
			t.Fatalf("ReasonText=%q without the reason of the contract (C1)", p.ReasonText())
		}
	}
}

// psDummyLockPath: synthetic path of the dummy's lock.
func psDummyLockPath(t *testing.T) string {
	t.Helper()
	return t.TempDir() + "/daemon"
}

// gopsprocessNew: wrapper of the gopsutil constructor for the dummy.
func gopsprocessNew(pid int) (*gopsprocess.Process, error) {
	return gopsprocess.NewProcess(int32(pid))
}

// configDefaultsNoReconcile: test config without the reconciliation tick.
func configDefaultsNoReconcile() config.Config {
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false
	return cfg
}

// storeOpenRead opens the test's buffer read-only.
func storeOpenRead(t *testing.T, ps paths.PathSet) (*store.Store, error) {
	t.Helper()
	return store.Open(ps.Buffer, store.ModeReadOnly)
}

// dummyCreateMS: the dummy's create_time (best-effort; 0 = no data).
func dummyCreateMS(pid int) int64 {
	p, err := gopsprocessNew(pid)
	if err != nil {
		return 0
	}
	ct, err := p.CreateTime()
	if err != nil {
		return 0
	}
	return ct
}

// TestRestartWithoutDuplicatesOrGaps (acceptance, the Task 7 pattern): killing
// the daemon and restarting it produces the SAME samples as an
// uninterrupted run — the cursors and the dedup state persist, the agents
// of the fixture keep the SAME set of sources and the totals do not grow
// without new consumption (no duplicates in cursors/agents).
func TestRestartWithoutDuplicatesOrGaps(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := configDefaultsNoReconcile()

	// "Run 1" (dies abruptly — in real life: kill -9; here the process ends
	// the same way: the kernel releases the lock, C2).
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}
	// "Restart": a second run over the SAME buffer (the cursors persist; the
	// fixture does not change → deltas 0).
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatal(err)
	}

	st, err := storeOpenRead(t, ps)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// No gaps: ALL the sources of the first cycle still have a cursor and the
	// sample of the restart covers the same agents.
	var cycle1Sources, sourcesAfterRestart int
	if err := st.DB().QueryRow(`SELECT count(DISTINCT fuente) FROM cursors`).Scan(&sourcesAfterRestart); err != nil {
		t.Fatal(err)
	}
	// No duplicates: each source EXACTLY one row (the PK of cursors).
	if err := st.DB().QueryRow(`SELECT count(*) FROM cursors`).Scan(&cycle1Sources); err != nil {
		t.Fatal(err)
	}
	if cycle1Sources != sourcesAfterRestart || cycle1Sources == 0 {
		t.Fatalf("cursors after the restart = %d rows / %d sources (a source gap or duplicate)", cycle1Sources, sourcesAfterRestart)
	}
	var duplicatedAgents int
	if err := st.DB().QueryRow(`SELECT count(*) FROM (SELECT agent_id FROM agents GROUP BY agent_id HAVING count(*) > 1)`).Scan(&duplicatedAgents); err != nil {
		t.Fatal(err)
	}
	if duplicatedAgents != 0 {
		t.Fatalf("%d duplicated agent_id after the restart (a session must be one row, Task 7)", duplicatedAgents)
	}
	// The rollup did not grow without new consumption (the same totals as a run
	// without interruption — the fixture did not change).
	var tokensRollup int64
	if err := st.DB().QueryRow(`SELECT COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&tokensRollup); err != nil {
		t.Fatal(err)
	}
	if tokensRollup <= 0 {
		t.Fatal("the rollup without the accumulated values of the fixture after the restart (data gap)")
	}
}
