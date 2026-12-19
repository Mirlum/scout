package cli

// Task 6 (req 5): status's header and doctor's check with the daemon's
// downtime and supervision; and the output of the new `service status`
// command.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/paths"
)

// TestHeaderTextTask6 (req 5): status's header adds how long the daemon has
// been down (honest source: the buffer's last write) and the supervision.
func TestHeaderTextTask6(t *testing.T) {
	nowMS := time.Now().UnixMilli()
	downtime := nowMS - int64(90*time.Second/time.Millisecond)
	health := DaemonHealth{
		Probe:        orphanProbe(),
		Running:      false,
		LastSampleMS: downtime,
		NowMS:        nowMS,
		StaleAfter:   5 * time.Minute,
		DownSinceMS:  downtime,
		Supervision:  &SupervisionInfo{Probed: true, Detail: "no scheduled task"},
	}
	txt := health.HeaderText()
	if !strings.Contains(txt, "down for") {
		t.Fatalf("header without the downtime (Task 6 req 5): %s", txt)
	}
	if !strings.Contains(txt, "last buffer write") {
		t.Fatalf("header without declaring the estimate's source (honesty): %s", txt)
	}
	if !strings.Contains(txt, "supervision: not installed") {
		t.Fatalf("header without the supervision: %s", txt)
	}
	if !strings.Contains(txt, "run `scout install`") {
		t.Fatalf("the supervision warning must be actionable: %s", txt)
	}

	// Live daemon: supervision installed and WITHOUT a downtime warning.
	liveHealth := DaemonHealth{
		Probe:       liveProbe(),
		Running:     true,
		NowMS:       nowMS,
		StaleAfter:  5 * time.Minute,
		Supervision: &SupervisionInfo{Probed: true, Installed: true, Restart: true},
	}
	liveText := liveHealth.HeaderText()
	if strings.Contains(liveText, "down for") {
		t.Fatalf("with a live daemon the header must NOT announce downtime: %s", liveText)
	}
	if !strings.Contains(liveText, "supervision: installed (automatic restart)") {
		t.Fatalf("live header without the supervision: %s", liveText)
	}
	// Not probed: the header says NOTHING about supervision (nil = honest).
	nilHealth := DaemonHealth{Probe: liveProbe(), Running: true, NowMS: nowMS}
	if strings.Contains(nilHealth.HeaderText(), "supervision") {
		t.Fatalf("unprobed supervision must not appear: %s", nilHealth.HeaderText())
	}
}

// TestDoctorCheckSupervision (req 5): doctor's new check.
func TestDoctorCheckSupervision(t *testing.T) {
	ps := paths.PathSet{DaemonLock: filepath.Join(t.TempDir(), "daemon.lock")}

	// Installed with restart → OK.
	b := &checkBuilder{}
	health := DaemonHealth{Supervision: &SupervisionInfo{Probed: true, Installed: true, Restart: true, Detail: "task ok"}}
	checkSupervision(b, ps, health)
	if c := stepState(b, "state"); c != CheckOK {
		t.Fatalf("installed with restart → %s (want OK)", c)
	}

	// No supervision, with a previous lock (there was a daemon) → actionable WARN.
	os.WriteFile(ps.DaemonLock, []byte("PID 1 2026-01-01T00:00:00Z\n"), 0o600)
	b2 := &checkBuilder{}
	health2 := DaemonHealth{Supervision: &SupervisionInfo{Probed: true, Detail: "no task"}}
	checkSupervision(b2, ps, health2)
	c2 := b2.checks[0]
	if c2.State != CheckWARN || !strings.Contains(c2.Detail, "scout install") {
		t.Fatalf("no supervision and a previous daemon → %+v (want actionable WARN)", c2)
	}

	// No supervision and NO trace of a daemon → INFO (legitimate state).
	b3 := &checkBuilder{}
	os.Remove(ps.DaemonLock)
	checkSupervision(b3, ps, health2)
	if b3.checks[0].State != CheckINFO {
		t.Fatalf("no previous daemon and no supervision → %s (want INFO)", b3.checks[0].State)
	}
}

// orphanProbe returns the probe of a synthetic orphan lock.
func orphanProbe() daemon.LockProbe {
	return daemon.LockProbe{
		Path:      "daemon.lock",
		Exists:    true,
		HolderPID: 999999,
	}
}

// liveProbe returns the probe of a lock held by the daemon.
func liveProbe() daemon.LockProbe {
	return daemon.LockProbe{Path: "daemon.lock", Exists: true, Held: true, HolderPID: 4242, PIDAlive: true, HolderIdentity: true}
}

// stepState finds the check by name and returns its state (local helper).
func stepState(b *checkBuilder, name string) CheckState {
	for _, c := range b.checks {
		if c.Name == name {
			return c.State
		}
	}
	return ""
}

// TestServiceStatusRegistered: the new command is in the root (cobra) with
// its actionable help (Task 6: ONLY this command is new — it does not
// duplicate install/uninstall).
func TestServiceStatusRegistered(t *testing.T) {
	var out bytes.Buffer
	root := NewRootCmd()
	root.SetOut(&out)
	root.SetArgs([]string{"service", "status", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"service status", "supervision", "scout install"} {
		if !strings.Contains(got, want) {
			t.Fatalf("service status help without %q:\n%s", want, got)
		}
	}
}

// TestServiceStatusRender (req 4): the new command's output (table + JSON)
// with a BUILT view (the host's real probe is not fixed in a test).
func TestServiceStatusRender(t *testing.T) {
	v := ServiceStatusView{
		GeneratedAtMS:   time.Now().UnixMilli(),
		Supervision:     SupervisionInfo{Probed: true, Installed: true, Restart: true, Detail: "task with restart"},
		Daemon:          DaemonStatus{Running: false, Reason: "orphan lock: PID 999999 of the lock is dead → daemon_not_running (C1)"},
		DownSinceMS:     time.Now().UnixMilli() - 60_000,
		NowMS:           time.Now().UnixMilli(),
		ContractVersion: ContractVersion,
	}
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	renderServiceStatus(f, v, false)
	b, _ := os.ReadFile(f.Name())
	out := string(b)
	for _, want := range []string{
		"service status",
		"supervision: installed (automatic restart)",
		"daemon_not_running",
		"down for",
		"last buffer write",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("service status output without %q:\n%s", want, out)
		}
	}

	// --json: the view comes out fully encoded.
	f2, _ := os.CreateTemp(t.TempDir(), "out")
	defer f2.Close()
	renderServiceStatus(f2, v, true)
	b2, _ := os.ReadFile(f2.Name())
	if !bytes.Contains(b2, []byte(`"supervision"`)) || !bytes.Contains(b2, []byte(`"restart_on_failure": true`)) {
		t.Fatalf("service status --json incomplete:\n%s", b2)
	}
}
