package resbudget

// Resource-budget measurement (§9.4, R9, step 6 §12):
//
//   - RSS and CPU with gopsutil v4, on the three platforms (Windows:
//     GetProcessMemoryInfo/Toolhelp32 via gopsutil; macOS: ru_maxrss/sysctl;
//     Linux: /proc). No cgo. Sampler measures the process ITSELF (doctor, §7);
//     ChildSampler measures a SUBPROCESS — TestResourceBudget measures the
//     REAL `scout` binary (child) because the design budget belongs to the
//     daemon, not to the test binary that invokes it.
//   - DUAL assertion (R9): the RELATIVE margin against a baseline measured on
//     the SAME runner (measured ≤ Margin × Base on the same real binary over a
//     MINIMAL tree — comparable in shape; the empty tree of §9.4 is recorded as
//     a reference) is the primary assertion; the configurable ABSOLUTE caps are
//     the safety net that keeps a weak baseline from hiding a regression (R9).
//     There are TWO RSS caps with distinct names (T4): the resident
//     `rss_max_mb` (50 MB, untouched) and the cold one-shot's own
//     `rss_once_max_mb` (46 MB, set from the peak measured at full scale);
//     CPU < 1 % idle / < 3 % storm.
//   - The caps and the margin live in config (resbudget.*, §7) and can be
//     overridden by env to iterate: NEVER hardcoded in the test.
//
// The scenario test (TestResourceBudget) lives in resbudget_test.go; this file
// is the measurement library with no testing dependency.

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// Caps are the absolute caps (safety net) and the relative margin (primary
// assertion) of the budget (§9.4, R9). The design defaults live in
// internal/config (ResbudgetConfig); env can override them.
type Caps struct {
	RSSMaxMB float64 // resident peak RSS < 50 MB (resbudget.rss_max_mb; untouched)
	// RSSOnceMaxMB: the cap of the cold one-shot itself
	// (resbudget.rss_once_max_mb, §9.4/T4) — a process that scans the whole
	// tree once and dies. It was set from the peak MEASURED at full scale +
	// ~7 % of margin; kept apart from the resident one so it does not dilute
	// that safety net.
	RSSOnceMaxMB    float64
	CPUIdlePercent  float64 // CPU < 1 % of a core while idle (resbudget.cpu_idle_percent)
	CPUStormPercent float64 // CPU < 3 % under an event storm (resbudget.cpu_storm_percent)
	RSSMargin       float64 // relative margin against the baseline (resbudget.rss_margin, default 1.25)
	// CPUMarginPoints: ADDITIVE CPU margin in percentage points over the
	// baseline of the same runner ("average CPU ≤ base + margin", §9.4;
	// resbudget.cpu_margin_points, default 0.5). The relative CPU check only
	// applies when the baseline is significant (≥ CPUBaseWeakPercent): a
	// near-zero baseline would make the relative margin noisy — the absolute
	// cap is what covers that case (R9).
	CPUMarginPoints    float64
	CPUBaseWeakPercent float64 // baseline below which the relative check is skipped (R9)
}

// envOverride applies an env override over a value when it is defined and
// parseable (a garbage env is ignored with a warning from the caller; the real
// caps live in config).
func envOverride(name string, current float64) (float64, bool) {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return current, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || v <= 0 {
		return current, false
	}
	return v, true
}

// CapsFromEnv returns the caps with env overrides (local iteration and
// per-runner tuning without recompiling; config stays the primary source).
func CapsFromEnv(base Caps) (Caps, []string) {
	out := base
	var applied []string
	type pair struct {
		name string
		dst  *float64
	}
	for _, p := range []pair{
		{"SCOUT_RSS_CAP_MB", &out.RSSMaxMB},
		{"SCOUT_RSS_ONCE_CAP_MB", &out.RSSOnceMaxMB},
		{"SCOUT_CPU_REST_CAP", &out.CPUIdlePercent},
		{"SCOUT_CPU_STORM_CAP", &out.CPUStormPercent},
		{"SCOUT_RSS_MARGIN", &out.RSSMargin},
		{"SCOUT_CPU_MARGIN_PTS", &out.CPUMarginPoints},
	} {
		if v, changed := envOverride(p.name, *p.dst); changed {
			*p.dst = v
			applied = append(applied, fmt.Sprintf("%s=%.2f", p.name, v))
		}
	}
	return out, applied
}

// ---------------------------------------------------------------------------
// Sampler: peak RSS of the process itself (+ the option to include children in
// the CPU figure).

// Sampler samples the RSS and CPU of the process ITSELF (Windows:
// GetProcessMemoryInfo via gopsutil; macOS: ru_maxrss; Linux: VmHWM/VmRSS from
// /proc) — what doctor (§7) reports as the resource budget. The peak
// accumulates between Start and Stop; ResetPeak re-anchors it to the current
// RSS. To measure the REAL binary as a subprocess (TestResourceBudget) use
// ChildSampler.
type Sampler struct {
	p *process.Process

	mu   sync.Mutex
	peak float64 // MB of the process itself

	stop     chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
}

// NewSampler builds the sampler of the process itself.
func NewSampler() (*Sampler, error) {
	p, err := process.NewProcess(int32(os.Getpid()))
	if err != nil {
		return nil, fmt.Errorf("resbudget: own process: %w", err)
	}
	return &Sampler{
		p:       p,
		stop:    make(chan struct{}),
		stopped: make(chan struct{}),
	}, nil
}

// RSSMB reads the current RSS of the process itself, in MB.
func (s *Sampler) RSSMB() (float64, error) {
	mem, err := s.p.MemoryInfo()
	if err != nil {
		return 0, fmt.Errorf("resbudget: MemoryInfo: %w", err)
	}
	return float64(mem.RSS) / (1 << 20), nil
}

// Start launches the peak-RSS sampling every interval (internal goroutine).
func (s *Sampler) Start(interval time.Duration) {
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	go func() {
		defer close(s.stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				if rss, err := s.RSSMB(); err == nil {
					s.mu.Lock()
					if rss > s.peak {
						s.peak = rss
					}
					s.mu.Unlock()
				}
			}
		}
	}()
}

// PeakRSSMB returns the highest RSS seen since startup/the last reset.
func (s *Sampler) PeakRSSMB() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

// ResetPeak re-anchors the peak to the current RSS (to isolate the peak of ONE
// scenario). It also takes an immediate reading so it does not depend on the
// tick.
func (s *Sampler) ResetPeak() {
	if rss, err := s.RSSMB(); err == nil {
		s.mu.Lock()
		s.peak = rss
		s.mu.Unlock()
	}
}

// Stop stops the sampling (idempotent).
func (s *Sampler) Stop() {
	s.stopOnce.Do(func() { close(s.stop) })
	<-s.stopped
}

// ---------------------------------------------------------------------------
// ChildSampler: measurement of a SUBPROCESS (the real scout binary).

// ChildSampler measures the peak RSS and the accumulated CPU of ONE child
// process (the real `scout` binary, e.g. `watch --once` or the resident
// daemon): the §9.4 budget belongs to the daemon, not to the test binary that
// invokes it.
type ChildSampler struct {
	p        *process.Process
	interval time.Duration

	mu      sync.Mutex
	peak    float64 // MB of the child (RSS)
	accCPU  float64 // seconds of CPU accumulated from observed deltas
	cpuPrev float64
	wall0   time.Time

	stop    chan struct{}
	stopped chan struct{}
}

// NewChildSampler anchors to a live pid.
func NewChildSampler(pid int) (*ChildSampler, error) {
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return nil, fmt.Errorf("resbudget: child pid %d: %w", pid, err)
	}
	return &ChildSampler{p: p, stop: make(chan struct{}), stopped: make(chan struct{})}, nil
}

// Start launches the sampling (peak RSS + CPU from Times deltas) until Stop or
// the child's death (failed reads after the exit are ignored: the residual CPU
// of the last interval is negligible). ONE immediate reading: a one-shot child
// can die before the first tick.
func (c *ChildSampler) Start(interval time.Duration) {
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	c.interval = interval
	c.mu.Lock()
	c.wall0 = time.Now()
	// Immediate readings (10 ms × 3): a one-shot child can die before the
	// first tick and leave peak=0.
	for i := 0; i < 3; i++ {
		if mem, err := c.p.MemoryInfo(); err == nil {
			if rss := float64(mem.RSS) / (1 << 20); rss > c.peak {
				c.peak = rss
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if tt, terr := c.p.Times(); terr == nil {
		c.cpuPrev = tt.Total()
	}
	c.mu.Unlock()
	go func() {
		defer close(c.stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-c.stop:
				return
			case <-t.C:
				c.mu.Lock()
				if mem, err := c.p.MemoryInfo(); err == nil {
					if rss := float64(mem.RSS) / (1 << 20); rss > c.peak {
						c.peak = rss
					}
				}
				if tt, err := c.p.Times(); err == nil {
					if d := tt.Total() - c.cpuPrev; d > 0 {
						c.accCPU += d
					}
					c.cpuPrev = tt.Total()
				}
				c.mu.Unlock()
			}
		}
	}()
}

// PeakRSSMB: highest RSS observed for the child.
func (c *ChildSampler) PeakRSSMB() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

// RSSMB reads the child's current RSS (it must be alive).
func (c *ChildSampler) RSSMB() (float64, error) {
	mem, err := c.p.MemoryInfo()
	if err != nil {
		return 0, fmt.Errorf("resbudget: child MemoryInfo: %w", err)
	}
	return float64(mem.RSS) / (1 << 20), nil
}

// CPUAverage returns the child's average CPU % of a core since Start
// (accumulated CPU from deltas / wall seconds × 100).
func (c *ChildSampler) CPUAverage() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	wall := time.Since(c.wall0).Seconds()
	if wall <= 0 {
		return 0
	}
	return c.accCPU / wall * 100
}

// Stop stops the sampling (idempotent).
func (c *ChildSampler) Stop() {
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
	<-c.stopped
}

// CPUMark is the start of a CPU WINDOW of the child (the idle/storm scenarios
// measure ONLY their own window: the resident's first cycle is real work and
// must not inflate the idle figure).
type CPUMark struct {
	cpu0  float64
	wall0 time.Time
	valid bool
}

// CPUMark takes the child's Times reading (alive).
func (c *ChildSampler) CPUMark() (CPUMark, error) {
	t, err := c.p.Times()
	if err != nil {
		return CPUMark{}, fmt.Errorf("resbudget: child Times: %w", err)
	}
	return CPUMark{cpu0: t.Total(), wall0: time.Now(), valid: true}, nil
}

// CPUWindowAvg returns the average CPU % of a core of the window since the
// mark (Δ Times / Δ wall × 100). The child must still be alive.
func (c *ChildSampler) CPUWindowAvg(m CPUMark) (float64, error) {
	if !m.valid {
		return 0, fmt.Errorf("resbudget: invalid CPU mark")
	}
	t, err := c.p.Times()
	if err != nil {
		return 0, fmt.Errorf("resbudget: child Times: %w", err)
	}
	wall := time.Since(m.wall0).Seconds()
	if wall <= 0 {
		return 0, fmt.Errorf("resbudget: non-positive CPU window")
	}
	return (t.Total() - m.cpu0) / wall * 100, nil
}

// ---------------------------------------------------------------------------
// DUAL assertion (§9.4, R9).

// Assertion is a measurement to validate with a DUAL assertion:
//   - PRIMARY: the relative margin against the baseline of the SAME runner
//     (measured ≤ Margin × Base) — only when Base > 0 and Margin > 0;
//   - SAFETY NET: the absolute cap (measured < Cap) — only when Cap > 0.
//
// R9: a weak baseline can hide a regression → the absolute cap ALWAYS applies;
// an anomalous baseline (slow runner) must not cause false positives of the
// cap: BaseWeak flags it and the failure explains the policy.
type Assertion struct {
	Scenario string  // e.g. "scenario A: one-shot over a large tree"
	Metric   string  // e.g. "rss_peak_mb" | "cpu_avg_percent"
	Unit     string  // "MB" | "%"
	Measured float64 // measured value
	Base     float64 // baseline of the same runner (0 = no baseline)
	Margin   float64 // MULTIPLICATIVE relative margin (0 = no check): ≤ Margin × Base
	// MarginPoints: ADDITIVE margin in points (CPU §9.4: "≤ base + margin").
	// Only one of Margin/MarginPoints should be > 0 per assertion.
	MarginPoints float64
	Cap          float64 // absolute cap (0 = no cap)
	BaseWeak     bool    // R9: baseline too weak for the relative check
}

// relativeExceeded evaluates the relative check (multiplicative or additive).
func (a Assertion) relativeExceeded() (bool, float64) {
	if a.BaseWeak || a.Base <= 0 {
		return false, 0
	}
	if a.Margin > 0 {
		return a.Measured > a.Margin*a.Base, a.Margin * a.Base
	}
	if a.MarginPoints > 0 {
		return a.Measured > a.Base+a.MarginPoints, a.Base + a.MarginPoints
	}
	return false, 0
}

// Violations returns the broken assertions with ACTIONABLE output: WHICH
// budget broke, how much was measured, what the baseline and the cap were, and
// which config/env key tunes the policy (§9.4: the test fails explaining, not
// just failing).
func (a Assertion) Violations() []string {
	var out []string
	ctx := fmt.Sprintf("[%s / %s] measured %.2f %s", a.Scenario, a.Metric, a.Measured, a.Unit)
	if exceeded, limit := a.relativeExceeded(); exceeded {
		mode := fmt.Sprintf("× %.2f", a.Margin)
		if a.MarginPoints > 0 {
			mode = fmt.Sprintf("+ %.2f", a.MarginPoints)
		}
		out = append(out, fmt.Sprintf(
			"%s — RELATIVE MARGIN EXCEEDED (R9): %.2f %s > base %.2f %s %s = %.2f %s. "+
				"Baseline of the same runner; policy: config resbudget.* (env SCOUT_RSS_MARGIN|SCOUT_CPU_MARGIN_PTS)",
			ctx, a.Measured, a.Unit, a.Base, a.Unit, mode, limit, a.Unit))
	}
	if a.Cap > 0 && a.Measured >= a.Cap {
		out = append(out, fmt.Sprintf(
			"%s — ABSOLUTE CAP EXCEEDED (safety net, R9): %.2f %s >= %.2f %s. "+
				"Policy: config resbudget.* / env SCOUT_RSS_CAP_MB|SCOUT_CPU_REST_CAP|SCOUT_CPU_STORM_CAP",
			ctx, a.Measured, a.Unit, a.Cap, a.Unit))
	}
	if len(out) == 0 && a.Base > 0 {
		out = append(out, fmt.Sprintf("%s — OK (base %.2f %s, cap %.2f %s)",
			ctx, a.Base, a.Unit, a.Cap, a.Unit))
	}
	return out
}

// Violated reports whether any assertion is broken.
func (a Assertion) Violated() bool {
	if exceeded, _ := a.relativeExceeded(); exceeded {
		return true
	}
	return a.Cap > 0 && a.Measured >= a.Cap
}

// RSSTrend summarizes a sequence of RSS readings (long run, §9.4: no leak — a
// non-increasing trend): first, last and last-minus-first delta.
func RSSTrend(samples []float64) (first, last, deltaMB float64) {
	if len(samples) == 0 {
		return 0, 0, 0
	}
	first, last = samples[0], samples[len(samples)-1]
	return first, last, last - first
}

// PlatformString identifies the runner in the CI log (R9: comparability).
func PlatformString() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}
