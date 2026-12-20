package resbudget

// TestResourceBudget (§9.4, R9, §12 step 6): resource budget as an
// automated test on the three platforms, measured on the REAL `scout`
// BINARY as a subprocess (the design budget belongs to the daemon,
// §1.1.5 — the test binary that invokes it is NOT the measured load).
//
//   - Baseline of the SAME runner (R9): the real binary runs over
//     (a) EMPTY tree — the literal §9.4 reference, logged in the CI log;
//     (b) MINIMAL tree (1×1×2) — the binary's floor + base idle CPU;
//     (c) HALF-SCALE tree — the base of the relative RSS margin: doubling
//     the load (full vs half) must grow the peak by at most ×margin, which
//     is the scaling-regression detector the margin protects (R9). A
//     baseline on an empty/minimal tree is structurally weaker than any
//     real load: the ratio against it would measure the cost of the work,
//     not a regression (mirrored R9).
//   - Scenarios (§9.4 generator: 50 projects × 20 sessions × 2000 JSONL
//     lines = 1000 sessions):
//     A) `watch --once` over the large tree → peak RSS (dual) + duration.
//     B) event storm with the P4 debounce active → CPU (real window of
//        Times) ≤ base + additive margin and < 3 % cap (R9).
//     C) idle (live daemon, no events, steady state after settle) →
//        CPU ≤ base + margin and < 1 % cap; no leak: RSS delta < 5 MB.
//     D) long run with N reconciliation cycles → stable RSS
//        (delta < 5 MB, non-increasing trend) and peak under the caps.
//   - DUAL assertion (R9): relative margin (primary) + absolute safety-net
//     caps. TWO RSS caps with distinct names (T4): the 50 MB resident
//     (`resbudget.rss_max_mb`, UNTOUCHED) for idle/storm/cycles and the
//     global peak, and the cold one-shot's OWN 46 MB
//     (`resbudget.rss_once_max_mb`, set from the measured 42.7 MB peak at
//     full scale + ~7 %) for scenario A. CPU < 1 % idle / < 3 % storm.
//     Caps/margins in config (resbudget.*) overridable by env; NOTHING
//     hardcoded here.
//   - TestEscaladoPicoAcotado (T5): the one-shot peak at 1/10 → 1/5 grows
//     BOUNDED (measured with a clean datadir: 22.7 → 29.1–30.0 MB, delta
//     +6.3–7.6 MB; fixed margin 10 MB; the previous 8 MB value was set
//     with persisted cursors, which hid the scan).
//
// Durations: CI-friendly defaults (the 60/120 s windows of §9.4 are
// enabled with SCOUT_RESBUDGET_FULL=1; adjustable via env).

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

// cpuWindowsN: number of consecutive windows in which a scenario's CPU is
// measured; the verdict uses the MEDIAN of their averages (a periodic
// daemon tick lands in one window only — see cpuMedian).
const cpuWindowsN = 5

// TestMain routes the storm-writer mode (storm writer in a separate
// subprocess: its cost is NOT part of the budget — it is the load generator).
func TestMain(m *testing.M) {
	switch os.Getenv("SCOUT_RESBUDGET_MODE") {
	case "storm-writer":
		os.Exit(runStormWriterMode())
	}
	os.Exit(m.Run())
}

// ---------------------------------------------------------------------------
// storm-writer mode (1-byte appends rotating across the .jsonl files — a
// truncated line that the parser re-parses, R13d).

func runStormWriterMode() int {
	root := os.Getenv("SCOUT_RESBUDGET_STORM_DIR")
	secs := durEnv("SCOUT_RESBUDGET_STORM", 15*time.Second)
	rate := durEnv("SCOUT_RESBUDGET_STORM_RATE", 20*time.Millisecond)
	if root == "" {
		return 2
	}
	var files []string
	slugDirs, err := os.ReadDir(root)
	if err != nil {
		return 1
	}
	for _, sd := range slugDirs {
		if !sd.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, sd.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				files = append(files, filepath.Join(root, sd.Name(), e.Name()))
			}
		}
	}
	if len(files) == 0 {
		return 0
	}
	deadline := time.Now().Add(secs)
	for i := 0; time.Now().Before(deadline); i++ {
		fh, err := os.OpenFile(files[i%len(files)], os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fh.Write([]byte{'x'})
			fh.Close()
		}
		time.Sleep(rate)
	}
	return 0
}

// ---------------------------------------------------------------------------
// helpers

func durEnv(name string, def time.Duration) time.Duration {
	if raw := strings.TrimSpace(os.Getenv(name)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func intEnv(name string, def int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	if n <= 0 {
		return def
	}
	return n
}

// runDirs resolves home + datadir for ONE run of the real binary following
// the SAME paths rules (§1.1): Windows → LOCALAPPDATA\scout;
// POSIX → XDG_DATA_HOME/scout; macOS → HOME/Library/Application
// Support. Everything under the synthetic home (principle 1: nothing
// outside the tmp).
func runDirs(t *testing.T) (home, datadir string, ps paths.PathSet) {
	t.Helper()
	home = t.TempDir()
	switch runtime.GOOS {
	case "windows":
		datadir = filepath.Join(home, "aw-xdg", "scout") // LOCALAPPDATA=home\aw-xdg
	case "darwin":
		datadir = filepath.Join(home, "Library", "Application Support", "scout") // HOME
	default:
		datadir = filepath.Join(home, "aw-xdg", "scout") // XDG_DATA_HOME=home\aw-xdg
	}
	ps = paths.PathSet{
		Datadir:    datadir,
		ConfigDir:  filepath.Join(home, ".config", "scout"), // D8 (all OSes)
		Buffer:     filepath.Join(datadir, "buffer.db"),
		HashKey:    filepath.Join(datadir, "hash.key"),
		DaemonLock: filepath.Join(datadir, "daemon.lock"),
		ManifestsD: filepath.Join(home, ".config", "scout", "manifests.d"),
	}
	return home, datadir, ps
}

// envFiltered builds the subprocess env: the overrides WIN and a previous
// key is removed (duplicate keys are undefined on Windows).
func envFiltered(overrides map[string]string) []string {
	out := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, dup := overrides[key]; dup {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// childEnv resolves the env of the real binary for a synthetic home: the
// harnesses see ~ and scout's datadir falls under the tmp (runDirs is its
// exact mirror).
func childEnv(home string) map[string]string {
	env := map[string]string{
		"HOME":        home,
		"USERPROFILE": home,
		"CGO_ENABLED": "0",
	}
	switch runtime.GOOS {
	case "windows":
		env["LOCALAPPDATA"] = filepath.Join(home, "aw-xdg") // datadir = ...\scout
	case "darwin":
		// datadir from HOME: nothing extra (runDirs replicates it).
	default:
		env["XDG_DATA_HOME"] = filepath.Join(home, "aw-xdg")
	}
	return env
}

// writeTestConfig writes the test config: watcher reconciliation ENABLED
// with a LONG interval (10 min), log at error level, P4 debounce with its
// default.
//
// WHY reconciliation enabled: the watcher only watches a project dir
// (slug) when it PROMOTES it (hot set, R11). With the reconciliation off,
// the slug dirs were NEVER promoted → the storm events did NOT reach the
// daemon → scenario B measured the daemon's background noise (a WAL
// checkpoint that landed in the window), NOT a storm: the storm coverage
// of the budget was EMPTY. With the reconciliation enabled (as in
// production) the promotion happens in the initial reconcile and the
// storm really arrives.
//
// The 10 min interval keeps the measurement windows clean: the initial
// reconcile (the one that promotes) happens at startup, and the periodic
// one does not land inside the 15 s windows.
func writeTestConfig(t *testing.T, home string) {
	t.Helper()
	cfgDir := filepath.Join(home, ".config", "scout")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	toml := "[watcher]\nreconcile_enabled = true\nreconcile_interval = \"10m\"\n[log]\nlevel = \"error\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "scout.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeCyclesConfig writes the scenario D config: SHORT reconciliation
// (N real cycles of the resident loop, §6.1) via --config.
func writeCyclesConfig(t *testing.T, path string, interval time.Duration) {
	t.Helper()
	toml := fmt.Sprintf("[watcher]\nreconcile_enabled = true\nreconcile_interval = %q\n[log]\nlevel = \"error\"\n", interval.String())
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

// buildBinary compiles the REAL binary (CGO_ENABLED=0, §8.3) and returns
// its path. In CI the previous step's build cache makes it instant.
func buildBinary(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "scout")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, goTool(), "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/scout")
	// The test binary's cwd is the package dir: the build runs at the module
	// root (./cmd/scout is a repo path).
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = envFiltered(map[string]string{"CGO_ENABLED": "0"})
	if outb, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the real binary: %v\n%s", err, outb)
	}
	return out
}

func goTool() string {
	if raw := strings.TrimSpace(os.Getenv("SCOUT_GO")); raw != "" {
		return raw
	}
	return "go"
}

// generateClaudeCodeTree writes the synthetic §9.4 tree under
// <home>/.claude/projects (claude-code layout: <slug>/<uuid>.jsonl). Canonical
// uuid file names (parser filter H6d). Returns total bytes.
func generateClaudeCodeTree(t *testing.T, home string, slugs, sessionsPerSlug, lines int) int64 {
	t.Helper()
	root := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	var total int64
	for s := 0; s < slugs; s++ {
		slug := fmt.Sprintf("-Users-dev-project-%02d", s)
		dir := filepath.Join(root, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < sessionsPerSlug; j++ {
			n := s*sessionsPerSlug + j
			uuid := fmt.Sprintf("%08x-0000-4000-8000-%012x", n+1, n+1)
			cwd := fmt.Sprintf("C:/Users/dev/project-%02d", s)
			var buf bytes.Buffer
			for k := 0; k < lines; k++ {
				ts := fmt.Sprintf("2026-12-04T%02d:%02d:%02d.000Z", (k/3600)%24, (k/60)%60, k%60)
				if k%2 == 0 { // turn: assistant (usage with message.id, H1/H3)
					fmt.Fprintf(&buf, `{"type":"assistant","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"assistant","model":"claude-sonnet-4-5","id":"msg-%08x-%06d",`+
						`"content":[{"type":"text","text":"turn %06d"}],`+
						`"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`+"\n",
						uuid, cwd, ts, n+1, k, k, 1000+(k%900), 100+(k%300), 50+(k%40), 10+(k%20))
				} else { // user between turns
					fmt.Fprintf(&buf, `{"type":"user","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"user","content":"prompt %06d"}}`+"\n",
						uuid, cwd, ts, k)
				}
			}
			f := filepath.Join(dir, uuid+".jsonl")
			if err := os.WriteFile(f, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			total += int64(buf.Len())
		}
	}
	return total
}

// runOnceChild runs `<bin> watch --once` and measures (wall, peak RSS, avg
// CPU over the child's whole life — for a one-shot the life IS the window).
func runOnceChild(t *testing.T, bin, home string, timeout time.Duration) (time.Duration, float64, float64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "watch", "--once")
	cmd.Env = envFiltered(childEnv(home))
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	t0 := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatalf("watch --once did not start: %v", err)
	}
	child, err := NewChildSampler(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("child sampler: %v", err)
	}
	child.Start(50 * time.Millisecond)
	werr := cmd.Wait()
	child.Stop()
	if werr != nil {
		t.Fatalf("watch --once failed: %v\noutput:\n%s", werr, output.String())
	}
	return time.Since(t0), child.PeakRSSMB(), child.CPUAverage()
}

// bufferSamples counts the buffer's samples (readonly: never touches the
// daemon, D5).
func bufferSamples(ps paths.PathSet) int {
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		return -1
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n); err != nil {
		return -1
	}
	return n
}

// waitForSamples waits until the buffer has ≥ n samples (first cycle of
// the resident) or fails on timeout. `output` is evaluated WHEN BUILDING the
// error: string() before waiting would leave the message with empty output.
func waitForSamples(t *testing.T, ps paths.PathSet, n int, timeout time.Duration, output func() string) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := -1
	for {
		last = bufferSamples(ps)
		if last >= n {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("buffer without %d samples after %s (last: %d)\ndaemon output:\n%s", n, timeout, last, output())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// resident is a live `watch` daemon measured by ChildSampler.
type resident struct {
	cmd     *exec.Cmd
	sampler *ChildSampler
	output  *bytes.Buffer
}

// waitForQuiet waits until the buffer stops growing: the daemon finished
// its startup work (first cycle + the watcher promotion flush after the
// initial reconcile). Without this wait, that work lands inside the idle
// window and pollutes the baseline with work that is NOT idle.
func waitForQuiet(t *testing.T, ps paths.PathSet, quiet time.Duration) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	last := bufferSamples(ps)
	settled := time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		n := bufferSamples(ps)
		if n != last {
			last = n
			settled = time.Now()
			continue
		}
		if time.Since(settled) >= quiet {
			return
		}
	}
	t.Fatalf("the daemon did not settle within 2 min (samples=%d): the startup work pollutes the window", last)
}

// cpuMedian measures the child's CPU over N consecutive windows and
// returns the MEDIAN of their averages (every window stays in the log for
// audit).
//
// WHY the median and not the average: the daemon has periodic ticks (the
// WAL checkpoint every 60 s) whose cost lands in ONE window; the average
// charged that spike to the whole window and the verdict depended on
// whether the tick landed inside or outside it (the measured value jumped
// between 0.00 % and 2.40 % for the SAME code — the test was bimodal, not
// the daemon noisy). The median of 5 windows discards the outlier: the
// verdict measures the SCENARIO (idle / storm), not a tick.
func cpuMedian(t *testing.T, s *ChildSampler, window time.Duration, n int) (float64, []float64) {
	t.Helper()
	measurements := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		mark, err := s.CPUMark()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(window)
		avg, err := s.CPUWindowAvg(mark)
		if err != nil {
			t.Fatal(err)
		}
		measurements = append(measurements, avg)
	}
	sorted := append([]float64(nil), measurements...)
	sort.Float64s(sorted)
	return sorted[len(sorted)/2], measurements
}

// startResident starts the real daemon (`<bin> watch`, resident mode;
// configExtra is an optional --config path) and waits for its first cycle.
// It registers the cleanup: if the test dies, the child does not stay alive
// holding the buffer/binary.
func startResident(t *testing.T, bin, home string, ps paths.PathSet, sessions int, configExtra string) *resident {
	t.Helper()
	args := []string{"watch"}
	if configExtra != "" {
		args = append(args, "--config", configExtra)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = envFiltered(childEnv(home))
	output := &bytes.Buffer{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		t.Fatalf("watch did not start: %v", err)
	}
	child, err := NewChildSampler(cmd.Process.Pid)
	if err != nil {
		cmd.Process.Kill()
		t.Fatalf("resident sampler: %v", err)
	}
	child.Start(50 * time.Millisecond)
	r := &resident{cmd: cmd, sampler: child, output: output}
	t.Cleanup(func() { r.stop() })
	// The first cycle scans the whole tree: wait for ALL the samples.
	waitForSamples(t, ps, sessions, 3*time.Minute, output.String)
	return r
}

// stop kills the resident and returns (average CPU over its whole life, output).
func (r *resident) stop() (float64, string) {
	cpu := r.sampler.CPUAverage()
	r.sampler.Stop()
	_ = r.cmd.Process.Kill()
	_ = r.cmd.Wait()
	return cpu, r.output.String()
}

// assertDual records/fails a DUAL assertion (§9.4, R9) with actionable output.
func assertDual(t *testing.T, a Assertion) {
	t.Helper()
	if a.Violated() {
		for _, line := range a.Violations() {
			t.Error(line)
		}
		return
	}
	if lines := a.Violations(); len(lines) > 0 {
		t.Log(lines[0])
	}
}

// runnerBaseline is the baseline of the SAME real binary on the SAME runner.
type runnerBaseline struct {
	RSSPeakMB  float64 // one-shot on minimal tree (the binary's floor)
	CPUIdlePct float64 // minimal resident at rest (steady state)
}

// measureBaseline runs the baseline of the real binary on the SAME runner:
//   - EMPTY tree — the literal §9.4 reference, log-only;
//   - MINIMAL tree (1×1×2) one-shot ×2 — the binary's floor;
//   - MINIMAL resident tree — base idle CPU (steady state);
//   - HALF-SCALE tree one-shot ×2 — the base of the relative RSS margin:
//     doubling the load (full vs half) must grow the peak by at most ×margin —
//     the SCALING-regression detector the margin protects (R9). A baseline on
//     an empty/minimal tree is structurally weaker than any real load: the
//     ratio against it would measure the cost of the work, not a regression.
func measureBaseline(t *testing.T, bin string, idle time.Duration, slugs, lines int) (runnerBaseline, float64) {
	t.Helper()

	// (a) EMPTY (§9.4 reference).
	emptyHome, _, _ := runDirs(t)
	writeTestConfig(t, emptyHome)
	_, rssEmpty, _ := runOnceChild(t, bin, emptyHome, 2*time.Minute)
	t.Logf("§9.4 reference (EMPTY tree, no harnesses): rss_peak=%.1f MB — CI record (R9)", rssEmpty)

	// (b)+(c) MINIMAL: binary floor + base idle CPU.
	minHome, _, psMin := runDirs(t)
	writeTestConfig(t, minHome)
	generateClaudeCodeTree(t, minHome, 1, 1, 2)
	rssMin := 0.0
	for i := 0; i < 2; i++ { // ×2: robust peak (the working set is noisy)
		_, peak, _ := runOnceChild(t, bin, minHome, 2*time.Minute)
		rssMin = max(rssMin, peak)
	}
	res := startResident(t, bin, minHome, psMin, 1, "")
	// The daemon finishes its startup work (cycle + promotion flush): wait
	// until the buffer settles before measuring the idle CPU.
	waitForQuiet(t, psMin, 2*time.Second)
	time.Sleep(2 * time.Second) // settle: steady state, not the startup
	cpuIdle, _ := cpuMedian(t, res.sampler, idle/cpuWindowsN, cpuWindowsN)
	res.stop()

	// (d) HALF SCALE: base of the relative RSS margin (½ of the large tree).
	halfHome, _, _ := runDirs(t)
	writeTestConfig(t, halfHome)
	generateClaudeCodeTree(t, halfHome, slugs/2, 20, lines)
	rssHalf := 0.0
	for i := 0; i < 2; i++ {
		_, peak, _ := runOnceChild(t, bin, halfHome, 10*time.Minute)
		rssHalf = max(rssHalf, peak)
	}
	t.Logf("runner baselines: minimal=%.1f MB (empty %.1f MB), half-scale=%.1f MB, cpu_idle=%.2f%%",
		rssMin, rssEmpty, rssHalf, cpuIdle)

	return runnerBaseline{RSSPeakMB: rssMin, CPUIdlePct: cpuIdle}, rssHalf
}

// ---------------------------------------------------------------------------
// THE TEST

func TestResourceBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("resource budget skipped in -short (real-time measurement)")
	}

	// Caps/margins: design config + env overrides (§9.4/R9).
	rb := config.Defaults().Resbudget
	caps, appliedEnv := CapsFromEnv(Caps{
		RSSMaxMB:           rb.RSSMaxMB,
		RSSOnceMaxMB:       rb.RSSOnceMaxMB,
		CPUIdlePercent:     rb.CPUIdlePercent,
		CPUStormPercent:    rb.CPUStormPercent,
		RSSMargin:          rb.RSSMargin,
		CPUMarginPoints:    rb.CPUMarginPoints,
		CPUBaseWeakPercent: 0.30, // R9: CPU base < 0.30 % → relative not significant. The idle base is near-zero on every platform (ubuntu/windows ~0.00 %, macOS varies 0.08–0.18 %: the darwin process prober costs ~18 ms per 15 s tick), and the storm's INHERENT file-open work exceeds any small relative margin — so with a near-zero base the relative check is skipped and the absolute storm cap gates (owner decision 20-dic-2026; raised from 0.05 % so macOS's near-zero idle counts as weak like the others, 0.30 % covering its observed variability with margin).
	})
	if len(appliedEnv) > 0 {
		t.Logf("caps with env override: %v", appliedEnv)
	}

	// Durations (CI-friendly defaults; full §9.4: FULL=1 → 60/120 s).
	idleDur := durEnv("SCOUT_RESBUDGET_IDLE", 15*time.Second)
	stormDur := durEnv("SCOUT_RESBUDGET_STORM", 15*time.Second)
	// N windows of scenario D. DEFAULT 3: the FIRST window is DISCARDED
	// from the delta (see scenario D: with the resident starting up it
	// measures the startup, not the steady state); ≥2 comparable windows
	// remain. Longer audit with SCOUT_RESBUDGET_CYCLES=10. (The Windows
	// working-set ratchet of ~1.8 MB/cycle that motivated a low default
	// was the Save peak with marshalIndent + the historical buckets of the
	// dedup state: fixed in v1.5 — streaming Save + map rebuild after
	// consolidation.)
	cycles := intEnv("SCOUT_RESBUDGET_CYCLES", 3)
	onceLimit := durEnv("SCOUT_RESBUDGET_ONCE_LIMIT", 5*time.Minute)
	// CPU measurement windows: each scenario is split into consecutive
	// windows and the MEDIAN of their averages is taken (a periodic daemon
	// tick —e.g. the WAL checkpoint— lands in one window only and must not
	// decide the verdict; see cpuMedian).
	cpuWindow := idleDur / cpuWindowsN
	stormWindow := stormDur / cpuWindowsN
	if os.Getenv("SCOUT_RESBUDGET_FULL") != "" {
		idleDur, stormDur = 60*time.Second, 120*time.Second
	}

	// REAL binary + §9.4 generator (50 projects × 20 sessions × 2000 lines
	// = 1000 sessions, ~594 MB). TEST'S DEFAULT SCALE: 1/10 (100 sessions,
	// fast local runs). CI runs the FULL design scale
	// (SCOUT_RESBUDGET_SCALE=1/1 in ci.yml): with the H1 dedup-state
	// optimization (v1.5: streaming Save + global cap at Store scale + map
	// rebuild — see README) the RSS < 50 MB budget DOES hold at full scale
	// (measured 40.1 MB in v1.5; re-measured 42.6–43.1 MB on 2026-12-08 in
	// 3 runs, bounded/sublinear scaling (1/10 → 1/5: +6.3–7.6 MB; the
	// one-shot also has its own 46 MB cap, T4).
	// DUAL assertion intact (R9): relative margin ×1.25 + absolute cap.
	const designSlugs, designLines = 50, 2000
	slugs, lines := designSlugs/10, designLines/10
	if scale := strings.TrimSpace(os.Getenv("SCOUT_RESBUDGET_SCALE")); scale != "" {
		var num, den int
		if _, err := fmt.Sscanf(scale, "%d/%d", &num, &den); err == nil && num > 0 && den > 0 {
			slugs, lines = designSlugs*num/den, designLines*num/den
			slugs, lines = max(slugs, 2), max(lines, 4)
		}
	}
	bin := buildBinary(t)
	home, _, ps := runDirs(t)
	writeTestConfig(t, home)
	const sessionsPerSlug = 20
	treeBytes := generateClaudeCodeTree(t, home, slugs, sessionsPerSlug, lines)
	sessionsTotal := slugs * sessionsPerSlug
	t.Logf("synthetic tree: %d slugs × %d sessions × %d lines = %d sessions, %.1f MB (§9.4)",
		slugs, sessionsPerSlug, lines, sessionsTotal, float64(treeBytes)/(1<<20))

	// Baseline of the SAME runner (real binary, subprocess) — R9.
	base, rssHalfBase := measureBaseline(t, bin, min(idleDur, 4*time.Second), slugs, lines)
	t.Logf("BASELINE same runner (R9, CI record): minimal=%.1f MB, half-scale=%.1f MB, cpu_idle=%.2f%%, platform=%s",
		base.RSSPeakMB, rssHalfBase, base.CPUIdlePct, PlatformString())
	if base.RSSPeakMB <= 0 || rssHalfBase <= 0 {
		t.Fatalf("invalid baseline (minimal=%.1f, half=%.1f): the meter does not work on %s",
			base.RSSPeakMB, rssHalfBase, PlatformString())
	}
	// R9: the RELATIVE RSS check only applies when the base is NOT
	// dominated by the binary's floor — DETERMINISTIC rule (base < 3 ×
	// floor): at CI scale the half-scale tree stays stuck to the binary's
	// floor (18-24 MB vs 9-12 MB) and the ratio would measure the cost of
	// the work, not a regression; at the §9.4 generator's scale the base
	// (≈379 MB ≫ 3 × floor) DOES trigger the relative check. The absolute
	// cap covers the weak case ALWAYS, and the numbers land in the CI log
	// for run-to-run comparability (R9).
	rssWeak := rssHalfBase < 3*base.RSSPeakMB

	globalPeak := 0.0

	// ---- Scenario A: `watch --once` over the large tree (§9.4.1) ----
	// ×2 runs: the working-set peak is noisy (Go GC); the max of two is
	// the real (conservative) peak.
	t0 := time.Now()
	peakA := 0.0
	for i := 0; i < 2; i++ {
		_, peak, _ := runOnceChild(t, bin, home, onceLimit)
		peakA = max(peakA, peak)
	}
	durA := time.Since(t0) / 2
	globalPeak = max(globalPeak, peakA)
	t.Logf("A one-shot large tree: %s/run, rss_peak=%.1f MB (one-shot cap %.0f MB; half-scale baseline %.1f MB)",
		durA, peakA, caps.RSSOnceMaxMB, rssHalfBase)
	// T4: the cold one-shot asserts against ITS OWN cap (measured at full
	// scale + ~7 % margin). The 50 MB resident is for idle/storm/cycles and
	// the global peak; the DUAL assertion (margin + cap) stays intact.
	assertDual(t, Assertion{
		Scenario: "scenario A: one-shot over large tree", Metric: "rss_peak_mb", Unit: "MB",
		Measured: peakA, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSOnceMaxMB, BaseWeak: rssWeak,
	})

	// ---- Resident for idle (C) and storm (B) ----
	res := startResident(t, bin, home, ps, sessionsTotal, "")
	// The daemon finishes its startup work (first cycle + the watcher
	// promotion flush after the initial reconcile): wait until the buffer
	// settles BEFORE measuring the idle window — otherwise that work lands
	// inside the idle window and pollutes the baseline.
	waitForQuiet(t, ps, 2*time.Second)

	// ---- Scenario C: idle (§9.4.3): no events → near-zero CPU, stable RSS ----
	// REAL CPU window (Times inside the window, after settle): the first
	// cycle is real work and is not charged to idle. The duration is split
	// into consecutive windows and the MEDIAN of their averages is taken (a
	// periodic tick lands in one window only).
	time.Sleep(3 * time.Second) // settle: steady state
	rssIdle0, err := res.sampler.RSSMB()
	if err != nil {
		t.Fatal(err)
	}
	avgIdle, idleWindows := cpuMedian(t, res.sampler, cpuWindow, cpuWindowsN)
	rssIdle1, err := res.sampler.RSSMB()
	if err != nil {
		t.Fatal(err)
	}
	peakIdle := res.sampler.PeakRSSMB()
	globalPeak = max(globalPeak, peakIdle)
	deltaIdle := rssIdle1 - rssIdle0
	t.Logf("C idle %s: cpu=%.2f%% (median of %d windows of %s: %v, base %.2f%%), rss %.1f → %.1f MB (delta %.2f MB)",
		idleDur, avgIdle, cpuWindowsN, cpuWindow, idleWindows, base.CPUIdlePct, rssIdle0, rssIdle1, deltaIdle)
	assertDual(t, Assertion{
		Scenario: "scenario C: idle without events", Metric: "cpu_avg_percent", Unit: "%",
		Measured: avgIdle, Base: base.CPUIdlePct, MarginPoints: caps.CPUMarginPoints,
		Cap: caps.CPUIdlePercent, BaseWeak: base.CPUIdlePct < caps.CPUBaseWeakPercent,
	})
	if deltaIdle > 5 {
		t.Errorf("scenario C: RSS grew %.2f MB during %s of idle (> 5 MB: leak in the event loop, §9.4.3)", deltaIdle, idleDur)
	}

	// ---- Scenario B: event storm with the P4 debounce active (§9.4.2) ----
	// The writer runs in ITS OWN subprocess (load generator, not budget);
	// the ChildSampler measures ONLY the daemon, and the CPU is the MEDIAN
	// of the storm windows (not the resident's whole life).
	//
	// The writer runs IN PARALLEL with the measurement: if it finished
	// first, the last window would measure idle and the median would hide
	// it.
	writerCtx, writerCancel := context.WithTimeout(context.Background(), stormDur+time.Minute)
	defer writerCancel()
	writer := exec.CommandContext(writerCtx, os.Args[0])
	writer.Env = envFiltered(map[string]string{
		"SCOUT_RESBUDGET_MODE":      "storm-writer",
		"SCOUT_RESBUDGET_STORM_DIR": filepath.Join(home, ".claude", "projects"),
		// + one window: the storm covers EVERY measured window.
		"SCOUT_RESBUDGET_STORM": (stormDur + stormWindow).String(),
	})
	var writerOut bytes.Buffer
	writer.Stdout = &writerOut
	writer.Stderr = &writerOut
	if err := writer.Start(); err != nil {
		t.Fatalf("storm writer: %v", err)
	}
	avgStorm, stormWindows := cpuMedian(t, res.sampler, stormWindow, cpuWindowsN)
	if werr := writer.Wait(); werr != nil {
		t.Fatalf("storm writer: %v\n%s", werr, writerOut.String())
	}
	peakStorm := res.sampler.PeakRSSMB()
	globalPeak = max(globalPeak, peakStorm)
	t.Logf("B storm %s: cpu=%.2f%% (median of %d windows of %s: %v, cap %.1f%%, idle base of the same daemon %.2f%%), rss_peak=%.1f MB",
		stormDur, avgStorm, cpuWindowsN, stormWindow, stormWindows, caps.CPUStormPercent, avgIdle, peakStorm)
	assertDual(t, Assertion{
		Scenario: "scenario B: event storm (debounce P4)", Metric: "cpu_avg_percent", Unit: "%",
		Measured: avgStorm, Base: avgIdle, MarginPoints: caps.CPUMarginPoints,
		Cap: caps.CPUStormPercent, BaseWeak: avgIdle < caps.CPUBaseWeakPercent,
	})
	assertDual(t, Assertion{
		Scenario: "scenario B: event storm", Metric: "rss_peak_mb", Unit: "MB",
		Measured: peakStorm, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSMaxMB, BaseWeak: rssWeak,
	})

	res.stop()

	// ---- Scenario D: long run with N cycles (stable memory, §9.4) ----
	// Resident with SHORT reconciliation (config via --config): each tick
	// runs ONE pipeline cycle (§6.1: one sample per session per cycle) —
	// RSS is sampled every 500 ms across the N cycles.
	cyclesCfg := filepath.Join(t.TempDir(), "cycles.toml")
	writeCyclesConfig(t, cyclesCfg, 2*time.Second)
	// The D resident reuses the buffer from scenarios A/B/C: startResident's
	// ABSOLUTE count is already satisfied and would NOT wait for its first
	// cycle (sampling would begin at startup). Anchor on the previous count
	// and wait for `sessionsTotal` NEW samples = first complete D cycle
	// before sampling.
	baseD := bufferSamples(ps)
	if baseD < 0 {
		t.Fatal("could not read the buffer before scenario D")
	}
	resD := startResident(t, bin, home, ps, sessionsTotal, cyclesCfg)
	// Deadline for the FIRST D cycle at 1/1 scale: the initial sweep re-reads
	// the whole tree (594 MB) on a slow runner and competes with the
	// runner's baseline; 3 min was tight (potential flake). 8 min leaves
	// margin without hiding a real hang: the failure stays explicit with the
	// real output.
	waitForSamples(t, ps, baseD+sessionsTotal, 8*time.Minute, resD.output.String)
	// Sampling every 250 ms: per WINDOW the RSS MINIMUM is taken — the
	// minimum filters the working-set ratchet (each cycle touches its
	// DedupStateStore.Save peak — fixed in v1.5: streaming Save —) and lets
	// only a REAL leak through (the working-set floor rises window by
	// window). The FIRST window is DISCARDED: it measures the startup/end
	// transient of the first cycle (12–20 MB) against the scan ramp (up to
	// 28 MB) and was the intermittent red at 1/1 scale; the delta is
	// computed across windows 2..N, already in steady state.
	const samplesPerCycle = 8
	var minPerCycle []float64
	curMin := 1e9
	for i := 0; i < cycles*samplesPerCycle; i++ {
		time.Sleep(250 * time.Millisecond)
		if rss, rerr := resD.sampler.RSSMB(); rerr == nil && rss > 0 {
			curMin = min(curMin, rss)
		}
		if (i+1)%samplesPerCycle == 0 {
			minPerCycle = append(minPerCycle, curMin)
			curMin = 1e9
		}
	}
	peakD := resD.sampler.PeakRSSMB()
	globalPeak = max(globalPeak, peakD)
	cpuD, outputD := resD.stop()
	if outputD != "" {
		t.Logf("D binary output (m8): %s", outputD)
	}
	// Audit: ALL measured windows (including the discarded one) go to the
	// CI log — without this the first-window discard is not auditable.
	t.Logf("measured windows: %v", minPerCycle)
	windows := minPerCycle
	if len(windows) > 1 {
		windows = windows[1:] // discard the startup (see above)
	}
	if len(windows) < 2 {
		t.Fatalf("scenario D: %d window(s) measured (%v) — after discarding the first, ≥2 are needed to measure a real delta; with SCOUT_RESBUDGET_CYCLES=2 the delta would be 0.00 and the gate would pass vacuously. Raise CYCLES (≥3) or the reconciliation interval",
			len(minPerCycle), minPerCycle)
	}
	fMin, lMin := windows[0], windows[len(windows)-1]
	deltaMin := lMin - fMin
	t.Logf("D long run: %d windows measured, %d compared (first discarded), min rss per window %.1f → %.1f MB (min delta %.2f MB), peak rss %.1f MB, cpu_total=%.2f%%",
		len(minPerCycle), len(windows), fMin, lMin, deltaMin, peakD, cpuD)
	// §9.4: no leak — the minima of windows 2..N are compared (the raw
	// delta is dominated by the Save peak ratchet and the startup
	// transient, which are NOT leak signals). Threshold intact: < 5 MB.
	if deltaMin > 5 {
		t.Errorf("scenario D: the min rss per window grew %.2f MB across %d windows (> 5 MB: per-cycle leak, §9.4)", deltaMin, len(windows))
	}
	assertDual(t, Assertion{
		Scenario: "scenario D: long run with cycles", Metric: "rss_peak_mb", Unit: "MB",
		Measured: peakD, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSMaxMB, BaseWeak: rssWeak,
	})
	_ = cpuD

	// ---- GLOBAL peak RSS of the budget under the absolute cap (§1.1.5) ----
	assertDual(t, Assertion{
		Scenario: "global peak RSS (one-shot + idle + storm + cycles)", Metric: "rss_peak_mb", Unit: "MB",
		Measured: globalPeak, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSMaxMB, BaseWeak: rssWeak,
	})

	t.Logf("REPORT resbudget (%s): bases minimal=%.1f MB media=%.1f MB cpu_idle=%.2f%% | A once=%.1fs rss=%.1f MB | "+
		"C idle cpu=%.2f%% rss_delta=%.2f MB | B storm cpu=%.2f%% rss=%.1f MB | "+
		"D %d cycles rss_min %.1f→%.1f MB (delta %.2f) | global rss=%.1f MB | caps one-shot<%.0f MB, resident<%.0f MB, cpu<%.1f%%/%.1f%%, margin rss×%.2f, cpu+%.2f pts",
		PlatformString(), base.RSSPeakMB, rssHalfBase, base.CPUIdlePct, durA.Seconds(), peakA,
		avgIdle, deltaIdle, avgStorm, peakStorm, cycles, fMin, lMin, deltaMin, globalPeak,
		caps.RSSOnceMaxMB, caps.RSSMaxMB, caps.CPUIdlePercent, caps.CPUStormPercent, caps.RSSMargin, caps.CPUMarginPoints)
}

// scalingMarginMB is the FIXED ADDITIVE margin of the scaling test
// (§9.4/T5): peak(1/5) ≤ peak(1/10) + scalingMarginMB. RE-MEASURED with a
// CLEAN datadir on every run (persisted cursors made runs 2 and 3 not
// re-read: 4.52 s → 0.63 s, and the peak was startup + accounting, not the
// scan): 1/10 = 22.7 MB, 1/5 = 29.1–30.0 MB → delta +6.3–7.6 MB when
// doubling the tree from 5.9 → 23.8 MB. 10 MB leaves ~1.3× slack over that
// delta (the working set is noisy across runs) and is still LESS than half
// the doubled tree (23.8 MB): if the peak grew with the input —e.g.
// re-materializing the dedup state in memory— the jump exceeds it and the
// test fails.
const scalingMarginMB = 10.0

// TestEscaladoPicoAcotado (T5, §9.4): the one-shot peak grows in a
// BOUNDED way when doubling the §9.4 generator tree — 1/10 (½ of 1/5) vs
// 1/5 of the full tree, on the SAME runner and with the SAME real binary.
// It measures ×2 runs per scale (the working set is noisy) and takes the
// maximum.
//
// WHY it must be bounded/sublinear: the peak's cost is the SCAN
// (line-by-line streaming, bounded buckets) and the H1 dedup state lives
// PER ROW in SQLite (v1.10), not in an in-memory document; doubling sources
// does not double the working set (measured: +6.3–7.6 MB when doubling the
// tree). Every MEASURED run starts from a clean datadir (cursor at 0):
// with persisted cursors the one-shot re-reads nothing and the measured
// peak would be startup + cursor accounting, not the sweep — a regression
// that accumulated state proportional to the tree during the scan would go
// undetected. The assertion is the detector that the real peak is still
// bounded/sublinear: if someone re-materializes the state of all sources,
// 1/5 pays for it and the fixed margin trips.
func TestEscaladoPicoAcotado(t *testing.T) {
	if testing.Short() {
		t.Skip("scaling test skipped in -short (real-time measurement)")
	}
	bin := buildBinary(t)
	const designSlugs, designLines, sessionsPerSlug = 50, 2000, 20

	measureScale := func(num, den int, label string) (float64, float64, int) {
		t.Helper()
		slugs := max(designSlugs*num/den, 2)
		lines := max(designLines*num/den, 4)
		home, datadir, _ := runDirs(t)
		writeTestConfig(t, home)
		treeBytes := generateClaudeCodeTree(t, home, slugs, sessionsPerSlug, lines)
		// Warm-up DISCARDED: the FIRST run of the freshly compiled binary
		// pays the executable's load in the working set (measured: 59.7 MB
		// cold vs ~29 MB hot for the SAME 5.9 MB tree). Without warming up,
		// the order of the scales would decide the result and the test
		// would measure the file cache, not the scaling.
		_, _, _ = runOnceChild(t, bin, home, 10*time.Minute)
		// But EVERY MEASURED run must see cursor at 0: the cursors live in
		// buffer.db and, if they survive the warm-up/previous run, the
		// one-shot re-reads no transcript (measured with the real binary:
		// 1st pass 4.52 s, later ones 0.63 s) and the measured peak would
		// be startup + cursor accounting, NOT the sweep the test must bound.
		// The binary stays hot; the datadir is discarded.
		peak := 0.0
		for i := 0; i < 2; i++ { // ×2: robust peak against working-set noise
			if err := os.RemoveAll(datadir); err != nil {
				t.Fatalf("cleaning the datadir before the measured run: %v", err)
			}
			_, p, _ := runOnceChild(t, bin, home, 10*time.Minute)
			peak = max(peak, p)
		}
		mb := float64(treeBytes) / (1 << 20)
		t.Logf("scaling %s: %d slugs × %d sessions × %d lines = %d sessions, %.1f MB → rss_peak=%.1f MB",
			label, slugs, sessionsPerSlug, lines, slugs*sessionsPerSlug, mb, peak)
		return peak, mb, slugs * sessionsPerSlug
	}

	peak10, mb10, ses10 := measureScale(1, 10, "1/10")
	peak5, mb5, ses5 := measureScale(1, 5, "1/5")

	// The 1/5 tree is EXACTLY double (slugs and lines) — the detector's
	// precondition: otherwise the fixed margin would not speak of scaling.
	if ses5 != 2*ses10 || mb5 < 1.8*mb10 {
		t.Fatalf("scaling precondition broken: 1/10=%d sessions/%.1f MB, 1/5=%d sessions/%.1f MB (1/5 must be ×2)",
			ses10, mb10, ses5, mb5)
	}

	limit := peak10 + scalingMarginMB
	t.Logf("SCALING (%s): peak 1/10=%.1f MB (%.1f MB of tree) → 1/5=%.1f MB (%.1f MB of tree), "+
		"delta=%+.1f MB, fixed margin=%.1f MB → limit %.1f MB",
		PlatformString(), peak10, mb10, peak5, mb5, peak5-peak10, scalingMarginMB, limit)
	if peak5 > limit {
		t.Errorf("UNBOUNDED scaling: peak 1/5 (%.1f MB) > peak 1/10 (%.1f MB) + %.1f MB = %.1f MB. "+
			"Doubling the tree doubled the working set — was the dedup state re-materialized in memory? (§9.4/T5)",
			peak5, peak10, scalingMarginMB, limit)
	}
}
