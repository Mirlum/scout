package cli

// Task 6 (requirement 3), end to end on the three platforms: a FORCED panic
// of the real binary (the SCOUT_FORCE_PANIC hook — no new command, nothing
// is duplicated) is written to the sink log and the process ends with exit
// 70. Before the change: stderr + exit 2 (measured empirically before
// touching the code; the sink received nothing).

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/paths"
)

// TestForcedPanicLogsAndExits70 (requirement 3 acceptance).
func TestForcedPanicLogsAndExits70(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the real binary: short mode")
	}
	bin := buildScoutBin(t)

	// Synthetic datadir: the child binary env + the test env (for
	// paths.Default() of this process) point to the same tmp. On Linux
	// XDG_DATA_HOME must be set (otherwise the datadir is
	// HOME/.local/share/scout, not tmp/scout).
	tmp := t.TempDir()
	overrides := map[string]string{
		"CGO_ENABLED":       "0",
		"SCOUT_FORCE_PANIC": "1",
	}
	if runtime.GOOS == "windows" {
		overrides["LOCALAPPDATA"] = tmp
		overrides["USERPROFILE"] = tmp
		t.Setenv("LOCALAPPDATA", tmp)
		t.Setenv("USERPROFILE", tmp)
	} else {
		overrides["HOME"] = tmp
		t.Setenv("HOME", tmp)
		if runtime.GOOS == "linux" {
			overrides["XDG_DATA_HOME"] = tmp
			t.Setenv("XDG_DATA_HOME", tmp)
		}
	}
	env := envFilteredFor(overrides)

	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(ps.Datadir, "scout.log")

	cmd := exec.Command(bin, "watch")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	if exitCode != 70 {
		t.Fatalf("forced panic exit code = %d (want 70):\n%s", exitCode, out)
	}
	if !strings.Contains(string(out), "panic: SCOUT_FORCE_PANIC") {
		t.Fatalf("stderr without the panic:\n%s", out)
	}

	// The sink received the panic (JSON log in <datadir>/scout.log).
	b, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("the sink log does not exist (%v): the panic died silently", rerr)
	}
	line := string(b)
	for _, want := range []string{
		`"level":"ERROR"`,
		"unrecovered panic",
		"SCOUT_FORCE_PANIC",
		"main.main",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("panic log without %q:\n%s", want, line)
		}
	}
	// Policy §6.2: no user home in clear in the log stack.
	if home, _ := os.UserHomeDir(); home != "" && home != tmp && strings.Contains(line, home) {
		t.Fatalf("policy §6.2: home in clear in the panic log:\n%s", line)
	}
}

// TestDaemonGoroutinePanicLogsAndExits70 (Task 6, revision — acceptance of
// the recover in the daemon GOROUTINES): a panic in a goroutine does NOT run
// the deferred calls of main (panic in goroutine B), so without the wrapper
// the process used to die with exit 2, stderr only. With the wrapper
// (conRecover → panicDeGoroutine): REDACTED message (§6.2) to stderr + to
// the sink log of the daemon and exit 70. Test hook:
// SCOUT_TEST_PANIC_GOROUTINE (same pattern as the SCOUT_FORCE_PANIC of
// main). The goroutine of the event path is "watcher events" (the watcher
// handler runs in its own goroutine).
func TestDaemonGoroutinePanicLogsAndExits70(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the real binary: short mode")
	}
	bin := buildScoutBin(t)

	// Synthetic datadir: the child binary env + the test env (for
	// paths.Default() of this process) point to the same tmp.
	tmp := t.TempDir()
	// The panic MESSAGE carries material that §6.2 redacts (a test API key
	// + a path of ANOTHER user — not the home, which the home→~ already
	// covers).
	panicMsg := "test panic with sk-abcdefgh123456 and C:\\Users\\otrouser\\proyecto\\sec.md"
	overrides := map[string]string{
		"CGO_ENABLED":                "0",
		"SCOUT_TEST_PANIC_GOROUTINE": panicMsg,
	}
	if runtime.GOOS == "windows" {
		overrides["LOCALAPPDATA"] = tmp
		overrides["USERPROFILE"] = tmp
		t.Setenv("LOCALAPPDATA", tmp)
		t.Setenv("USERPROFILE", tmp)
	} else {
		overrides["HOME"] = tmp
		t.Setenv("HOME", tmp)
		if runtime.GOOS == "linux" {
			overrides["XDG_DATA_HOME"] = tmp
			t.Setenv("XDG_DATA_HOME", tmp)
		}
	}
	env := envFilteredFor(overrides)

	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(ps.Datadir, "scout.log")

	cmd := exec.Command(bin, "watch")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	if exitCode != 70 {
		t.Fatalf("daemon goroutine panic exit code = %d (want 70):\n%s", exitCode, out)
	}
	// stderr: the MESSAGE goes out REDACTED (policy §6.2, revision).
	if !strings.Contains(string(out), "panic: test panic with [redacted] and C:\\Users\\[redacted-user]\\proyecto\\sec.md") {
		t.Fatalf("stderr without the redacted panic message:\n%s", out)
	}

	// The sink of the daemon (already open in <datadir>/scout.log) received
	// the panic WITH the goroutine name and the stack.
	b, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("the sink log does not exist (%v): the goroutine panic died silently", rerr)
	}
	line := string(b)
	for _, want := range []string{
		`"level":"ERROR"`,
		"unrecovered panic in goroutine watcher events",
		"daemon.go:", // file:line of the reduced stack trace (§6.2)
		"[redacted]", // the API key of the message
		`C:\\Users\\[redacted-user]\\proyecto\\sec.md`, // the path (JSON-escaped)
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("goroutine panic log without %q:\n%s", want, line)
		}
	}
	// Policy §6.2: neither the key nor the path of the panic value in clear.
	for _, forbidden := range []string{"sk-abcdefgh123456", "otrouser"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("policy §6.2: %q in clear in the panic log:\n%s", forbidden, line)
		}
	}
}
