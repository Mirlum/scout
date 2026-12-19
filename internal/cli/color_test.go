package cli

// Acceptance tests for the UNIQUE color mechanism (color.go):
//   - redirected output (pipe/file) → ZERO escape sequences;
//   - NO_COLOR=1 → no color even with a "terminal" (the pure decision with
//     tty=true proves it; the standard https://no-color.org wins in auto);
//   - --color=always + redirected output → escapes ARE emitted (the forced
//     mode exists to capture in CI/testing);
//   - --color=never / TERM=dumb → never;
//   - doctor/install/uninstall consume the SAME gate (colorEnabled);
//   - the log sink (logging) never carries ANSI.

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

// unsetEnv removes an environment variable with restoration (t.Setenv cannot
// UNSET, and the host's environment must not decide these tests: a CI with
// NO_COLOR or TERM=dumb defined must not leak in).
func unsetEnv(t *testing.T, k string) {
	t.Helper()
	old, had := os.LookupEnv(k)
	os.Unsetenv(k)
	t.Cleanup(func() {
		if had {
			os.Setenv(k, old)
		}
	})
}

// hostColorTest prepares the synthetic home to run the real root command
// (paths.Default() under a tempdir, like the other CLI tests).
func hostColorTest(t *testing.T) paths.PathSet {
	t.Helper()
	unsetEnv(t, "NO_COLOR")
	unsetEnv(t, "TERM")
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", "")
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", filepath.Join(home, "localappdata"))
	}
	ps, err := paths.Default()
	if err != nil {
		t.Fatalf("paths.Default: %v", err)
	}
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	return ps
}

// bufferWithAgent leaves a buffer with ONE agent and ONE fresh sample (the
// daemon is not running → the re-evaluated state is UNKNOWN daemon_not_running,
// C1 — the gray cell that on Windows came out as the literal `←[90m`).
func bufferWithAgent(t *testing.T, ps paths.PathSet) {
	t.Helper()
	now := timeNowMS()
	writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:s1", "claude-code", "", now)},
		[]model.Sample{sampleOf("a:root:s1", now-30_000, model.EstadoOK, "actividad", 1200, nil)})
}

// runRootCaptured runs the root command with os.Stdout redirected to a pipe
// (the read is CONCURRENT: a large output would block if nobody read it).
func runRootCaptured(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- b
	}()
	root := NewRootCmd()
	root.SetArgs(args)
	err = root.Execute()
	w.Close()
	os.Stdout = oldStdout
	out := string(<-read)
	r.Close()
	return out, err
}

// captureStdout runs fn with os.Stdout redirected and returns what was printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- b
	}()
	fn()
	w.Close()
	os.Stdout = oldStdout
	out := string(<-read)
	r.Close()
	return out
}

// ---------------------------------------------------------------- pure decision

// TestResolverColor: the full decision table (never/off ALWAYS wins;
// always/on ALWAYS forces; auto requires tty + no NO_COLOR +
// TERM != dumb + VT).
func TestResolverColor(t *testing.T) {
	cases := []struct {
		name                       string
		mode                       string
		tty, noColor, termDumb, vt bool
		want                       bool
	}{
		{"auto: terminal + clean env + VT", "auto", true, false, false, true, true},
		{"auto: redirected output (pipe)", "auto", false, false, false, true, false},
		{"auto: NO_COLOR defined beats the TTY (no-color.org)", "auto", true, true, false, true, false},
		{"auto: NO_COLOR with empty value ALSO counts (defined)", "auto", true, true, false, true, false},
		{"auto: TERM=dumb", "auto", true, false, true, true, false},
		{"auto: legacy Windows console without VT (silent degradation)", "auto", true, false, false, false, false},
		{"always forces even if the output is redirected", "always", false, false, false, true, true},
		{"always forces even with NO_COLOR", "always", true, true, true, false, true},
		{"never never (not even with a clean terminal)", "never", true, false, false, true, false},
		{"on = alias of always (config status.colors)", "on", false, true, true, true, true},
		{"off = alias of never (config status.colors)", "off", true, false, false, true, false},
		{"empty mode → auto", "", true, false, false, true, true},
		{"unknown mode → auto (does not break)", "weird", true, false, false, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolverColor(c.mode, c.tty, c.noColor, c.termDumb, c.vt); got != c.want {
				t.Fatalf("resolverColor(%q, tty=%v, noColor=%v, dumb=%v, vt=%v) = %v, want %v",
					c.mode, c.tty, c.noColor, c.termDumb, c.vt, got, c.want)
			}
		})
	}
}

// TestColorStandardEnvironment: colorEnv reads NO_COLOR (defined, ANY
// value) and TERM=dumb on ALL platforms.
func TestColorStandardEnvironment(t *testing.T) {
	unsetEnv(t, "NO_COLOR")
	unsetEnv(t, "TERM")
	if noColor, _ := colorEnv(); noColor {
		t.Fatal("no NO_COLOR defined: noColor=true")
	}
	t.Setenv("NO_COLOR", "0") // "any value including 0/empty" (no-color.org)
	t.Setenv("TERM", "xterm-256color")
	noColor, dumb := colorEnv()
	if !noColor || dumb {
		t.Fatalf("NO_COLOR=0 → (%v,%v), want (true,false)", noColor, dumb)
	}
	unsetEnv(t, "NO_COLOR")
	t.Setenv("TERM", "DUMB") // case-insensitive
	if _, dumb := colorEnv(); !dumb {
		t.Fatal("TERM=DUMB → dumb=false, want true")
	}
}

// ---------------------------------------------------------------- acceptance: status

// TestColorRedirectedOutputWithoutEscapes: `scout status` with stdout to a
// pipe/file does NOT emit ANY escape sequence (ZERO `\x1b[`).
func TestColorRedirectedOutputWithoutEscapes(t *testing.T) {
	ps := hostColorTest(t)
	bufferWithAgent(t, ps)
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status")
	// exit 3 is the design (daemon not running → persistent UNKNOWN, §7);
	// the report was already printed — what we assert is the OUTPUT.
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status: %v (output:\n%s)", err, out)
	}
	if !strings.Contains(out, "STATE") || !strings.Contains(out, "UNKNOWN") {
		t.Fatalf("the output does not show the expected table:\n%s", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("redirected output WITH ANSI escapes (must be plain text):\n%s", out)
	}
}

// TestColorNOColorWithoutEscapes: NO_COLOR=1 → no escapes even with a
// "yes" terminal (the terminal part is proven in TestResolverColor;
// here additionally the real command with redirected stdout).
func TestColorNOColorWithoutEscapes(t *testing.T) {
	ps := hostColorTest(t)
	bufferWithAgent(t, ps)
	t.Setenv("NO_COLOR", "1")
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status: %v (output:\n%s)", err, out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("NO_COLOR=1 with ANSI escapes (must be plain text):\n%s", out)
	}
	// In auto, the pure decision: tty YES + NO_COLOR → NO color (the strong
	// acceptance guarantee: "not even with a yes terminal").
	if resolverColor("auto", true, true, false, true) {
		t.Fatal("auto with tty=true and NO_COLOR=1 gave color, want NO color")
	}
}

// TestColorAlwaysForcesWithRedirectedOutput: --color=always + redirected
// stdout → escapes DO appear (the forced mode exists to capture), even with
// NO_COLOR defined.
func TestColorAlwaysForcesWithRedirectedOutput(t *testing.T) {
	ps := hostColorTest(t)
	bufferWithAgent(t, ps)
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status", "--color=always")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status --color=always: %v (output:\n%s)", err, out)
	}
	if !strings.Contains(out, "\x1b[") {
		t.Fatalf("--color=always with redirected output and NO escapes (must force):\n%s", out)
	}
	// always beats even NO_COLOR (the user's explicit force).
	t.Setenv("NO_COLOR", "1")
	out2, err := runRootCaptured(t, "status", "--color=always")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status --color=always with NO_COLOR: %v", err)
	}
	if !strings.Contains(out2, "\x1b[") {
		t.Fatalf("--color=always with NO_COLOR=1 and no escapes, want forced:\n%s", out2)
	}
}

// TestColorNeverDisablesColor: --color=never → no escapes (and the pure
// decision with a "yes" terminal neither).
func TestColorNeverDisablesColor(t *testing.T) {
	ps := hostColorTest(t)
	bufferWithAgent(t, ps)
	colorOn = true // previous state dirtied on purpose: never overrides it
	t.Cleanup(func() { colorOn = false })
	out, err := runRootCaptured(t, "status", "--color=never")
	if err != nil && !strings.Contains(err.Error(), ErrExit3.Error()) {
		t.Fatalf("status --color=never: %v", err)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("--color=never WITH escapes (never should):\n%s", out)
	}
	if !strings.Contains(out, "STATE") {
		t.Fatalf("empty/unexpected output:\n%s", out)
	}
	if resolverColor("never", true, false, false, true) {
		t.Fatal("never with terminal: want no color")
	}
}

// ---------------------------------------------------------------- single gate in doctor/install/uninstall

// TestColorDoctorRenderSingleGate: doctor's render consults the SAME gate
// (colorEnabled) — no color with redirected output and escapes only if the
// gate is active.
func TestColorDoctorRenderSingleGate(t *testing.T) {
	checks := []Check{
		{Group: "g", Name: "ok", State: CheckOK, Detail: "d"},
		{Group: "g", Name: "warn", State: CheckWARN, Detail: "d"},
		{Group: "g", Name: "fail", State: CheckFAIL, Detail: "d"},
		{Group: "g", Name: "other", State: CheckState("OTRO"), Detail: "d"}, // default branch (gray)
	}
	t.Cleanup(func() { colorOn = false })

	colorOn = false
	out := captureStdout(t, func() { renderDoctor(os.Stdout, checks, DoctorOptions{}) })
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("doctor with closed gate WITH escapes:\n%s", out)
	}
	if !strings.Contains(out, "[OK]") || !strings.Contains(out, "[FAIL]") {
		t.Fatalf("doctor without the expected states:\n%s", out)
	}

	colorOn = true
	out = captureStdout(t, func() { renderDoctor(os.Stdout, checks, DoctorOptions{}) })
	if !strings.Contains(out, ansiGreen+"OK"+ansiReset) || !strings.Contains(out, ansiRed+"FAIL"+ansiReset) {
		t.Fatalf("doctor with open gate WITHOUT the expected colors:\n%q", out)
	}
}

// TestColorRenderStepsSingleGate: install/uninstall no longer decide with
// their own isTTY (that was the second gate): they consult colorEnabled.
func TestColorRenderStepsSingleGate(t *testing.T) {
	steps := []Check{
		{Group: "install", Name: "binary", State: CheckOK, Detail: "d"},
		{Group: "install", Name: "user PATH", State: CheckFAIL, Detail: "d"},
	}
	t.Cleanup(func() { colorOn = false })

	colorOn = false
	out := captureStdout(t, func() { renderSteps(os.Stdout, "install", steps, false, false) })
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("renderSteps with closed gate WITH escapes:\n%s", out)
	}

	colorOn = true
	out = captureStdout(t, func() { renderSteps(os.Stdout, "install", steps, false, false) })
	if !strings.Contains(out, ansiRed+"FAIL"+ansiReset) {
		t.Fatalf("renderSteps with open gate without the FAIL color:\n%q", out)
	}
}

// TestColorStateSingleGate: colorState no longer receives the bool as a
// parameter: it consults colorEnabled (a single gate for the whole render).
func TestColorStateSingleGate(t *testing.T) {
	t.Cleanup(func() { colorOn = false })
	colorOn = false
	if got := colorState("ok"); got != "OK" {
		t.Fatalf("colorState with closed gate = %q, want \"OK\"", got)
	}
	colorOn = true
	if got := colorState("ok"); got != ansiGreen+"OK"+ansiReset {
		t.Fatalf("colorState with open gate = %q", got)
	}
	if got := colorState("unknown"); got != ansiGray+"UNKNOWN"+ansiReset {
		t.Fatalf("gray UNKNOWN = %q (the Windows literal ←[90m came from here without VT)", got)
	}
}

// ---------------------------------------------------------------- logs without ANSI

// TestLogsNeverANSI: the logging sink (datadir file) never emits escape
// sequences — color belongs to the CLI's render, never to the log.
func TestLogsNeverANSI(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scout.log")
	sink, err := logging.Open(path, logging.Options{Level: "info", Stderr: false})
	if err != nil {
		t.Fatal(err)
	}
	sink.Logger().Info("log test", "key", "value")
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\x1b[") {
		t.Fatalf("the log carries ANSI (never should):\n%s", b)
	}
	if len(b) == 0 {
		t.Fatal("the log came out empty: the test wrote nothing")
	}
}

// ---------------------------------------------------------------- flag hook in status's render

// TestColorSetupWiresFlag: setupColorMode wires root flag > config > auto.
// With out = pipe (non-TTY, like redirected output): auto → no color,
// config on/off are respected and the root flag overrides config.
func TestColorSetupWiresFlag(t *testing.T) {
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer outR.Close()
	defer outW.Close()

	cases := []struct {
		name   string
		args   []string // --color flags (empty = do not change)
		config string
		want   bool
	}{
		{"no flag nor config → auto (pipe → no color)", nil, "", false},
		{"config on → color even on pipe", nil, "on", true},
		{"config off → no color", nil, "off", false},
		{"flag always overrides config off", []string{"--color=always"}, "off", true},
		{"flag never overrides config on", []string{"--color=never"}, "on", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(func() { colorOn = false })
			cfg := defaultCfg()
			cfg.Status.Colors = c.config
			root := NewRootCmd()
			cmd, _, err := root.Find([]string{"status"})
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.ParseFlags(c.args); err != nil {
				t.Fatalf("ParseFlags(%v): %v", c.args, err)
			}
			setupColorMode(cmd, cfg, outW)
			if colorOn != c.want {
				t.Fatalf("colorOn = %v, want %v", colorOn, c.want)
			}
		})
	}
}
