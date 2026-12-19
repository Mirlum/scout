package cli

// DaemonHealth: THE daemon diagnosis (C1/C2) shared by `status` and
// `doctor` — ONE single logic (lock probe + freshness of the last sample
// against stale_after), THREE presentations:
//
//   - status, header: HeaderText() — "daemon: alive/not running (…) ·
//     last sample 4m ago" (req 3 of milestone C1/C2).
//   - doctor, check "lock/liveness (C2)": livenessDetail().
//   - doctor, check "freshness (C1)": Stale() + freshnessDetail().
//
// There used to be TWO logics (the probe's in status and checkDaemon's in
// doctor); now both consume THIS type: doctor and status agree by
// construction (a test compares both against the same lock fixture).

import (
	"fmt"
	"os"
	"time"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/paths"
)

// DaemonHealth is the shared daemon diagnosis (C1/C2).
type DaemonHealth struct {
	Probe        daemon.LockProbe // lock probe (C2; never taken)
	Running      bool             // probe.Running(): a live process owns the lock
	LastSampleMS int64            // epoch ms of the buffer's LAST sample (0 = no samples)
	NowMS        int64            // epoch ms of the evaluation instant (injectable clock in status)
	StaleAfter   time.Duration    // config thresholds.stale_after (C1)
	ProbeErr     error            // the lock probe was NOT conclusive (permissions/IO on the lockfile); nil = probe OK

	// Task 6 (req 5): how long the daemon has been down — the honest
	// source available is the buffer's LAST WRITE (most recent mtime of
	// buffer.db / buffer.db-wal; downSinceMS): the daemon is the ONLY
	// writer (D5), so the mark is an UPPER BOUND of the downtime —
	// if the buffer was idle, the daemon died AFTER that
	// write. The wording declares it ("est."). 0 = no buffer.
	DownSinceMS int64
	// Supervision (Task 6, req 4/5): nil = not probed (the header says
	// nothing). It is probed ONCE per invocation/command — --live reuses
	// it across cycles (a schtasks subprocess per cycle would break the
	// §9.4 CPU budget).
	Supervision *SupervisionInfo
}

// probeDaemonHealth builds the shared diagnosis: ProbeLock (C2, without
// taking the lock) + the freshness thresholds (C1) + the last buffer write
// (Task 6 req 5, downtime estimate). sup may be nil (not probed).
//
// If ProbeLock fails (permissions/IO on the lockfile) the struct is returned
// PARTIAL along with the error: the probe error affects the LOCK
// diagnosis (C2 — lockSummary/livenessDetail report it as "probe not
// available"), NOT the freshness (C1) — they are INDEPENDENT diagnoses and
// freshness is computable with the partial struct. Returning it empty
// would discard the already computed newest and freshness would fall to "last
// sample never" (Stale()=false → OK in doctor), hiding the real WARN of
// stale (regression of the error path from 5cf681c).
func probeDaemonHealth(ps paths.PathSet, cfg config.Config, now time.Time, newestSampleMS int64, sup *SupervisionInfo) (DaemonHealth, error) {
	probe, err := daemon.ProbeLock(ps.DaemonLock)
	health := DaemonHealth{
		Probe:        probe,
		Running:      probe.Running(),
		LastSampleMS: newestSampleMS,
		NowMS:        now.UnixMilli(),
		StaleAfter:   cfg.Thresholds.StaleAfter.D(),
		ProbeErr:     err,
		DownSinceMS:  downSinceMS(ps),
		Supervision:  sup,
	}
	return health, err
}

// downSinceMS is the honest source of "down for X" (Task 6,
// req 5): the buffer's LAST WRITE = most recent mtime between
// buffer.db and buffer.db-wal (the WAL carries the fresh writes, O7). The
// daemon is the ONLY writer (D5): the mark is an UPPER BOUND of the
// downtime (if the buffer was idle, the death is later than the
// write). 0 = no buffer. It is an mtime read: cheap for the
// budget (status, every --live cycle, doctor).
func downSinceMS(ps paths.PathSet) int64 {
	latest := int64(0)
	for _, p := range []string{ps.Buffer, ps.Buffer + "-wal"} {
		if st, err := os.Stat(p); err == nil {
			if ms := st.ModTime().UnixMilli(); ms > latest {
				latest = ms
			}
		}
	}
	return latest
}

// Stale reports whether the last sample expired stale_after (C1): the SAME
// threshold that evaluateStateInRead applies per agent and that doctor reports.
func (s DaemonHealth) Stale() bool {
	return s.LastSampleMS > 0 && s.NowMS-s.LastSampleMS > s.StaleAfter.Milliseconds()
}

// lockSummary is the compact lock diagnosis for the status header
// (same lock, same truth as doctor; shorter presentation):
//
//	alive (PID X) / not running (PID X dead / orphan lock) /
//	not running (no lock file) / not running (lock free).
func (s DaemonHealth) lockSummary() string {
	// Probe not conclusive (permissions/IO on the lockfile): neither
	// "alive" nor "not running" is asserted (honest report, ADR-0008) — the only
	// verifiable thing is the probe error itself.
	if s.ProbeErr != nil {
		return "probe not available (" + s.ProbeErr.Error() + ")"
	}
	switch {
	case s.Running:
		return fmt.Sprintf("alive (PID %d)", s.Probe.HolderPID)
	case !s.Probe.Exists:
		return "not running (no lock file)"
	case s.Probe.HolderPID > 0 && !s.Probe.PIDAlive:
		return fmt.Sprintf("not running (PID %d dead / orphan lock)", s.Probe.HolderPID)
	default:
		return "not running (free lock, no live holder)"
	}
}

// HeaderText is the daemon health line for the status header
// (req 3): daemon alive/no + the time of the last sample. Task 9: if the
// last sample already expired stale_after (frozen buffer — the Stale()
// signal already exists, same logic as doctor) the warning is ACTIONABLE: it says what to do.
// Task 6 (req 5): with the daemon down it adds HOW LONG it has been down (est. from
// the last buffer write, source documented in downSinceMS) and the
// state of the SUPERVISION (installed with automatic restart / not
// installed → run `scout install`). Shared by one-shot `status`
// and each --live cycle's frame.
func (s DaemonHealth) HeaderText() string {
	txt := "daemon: " + s.lockSummary()
	if !s.Running && s.DownSinceMS > 0 {
		txt += " — down for " + humanAgo(s.DownSinceMS, s.NowMS) +
			" (est.: last buffer write; if it was idle, the downtime is later)"
	}
	if s.LastSampleMS > 0 {
		txt += " · last sample " + humanAgo(s.LastSampleMS, s.NowMS)
	}
	if s.Stale() {
		txt += " — buffer not refreshed (older than stale_after): run `scout watch` to refresh"
	}
	if s.Supervision != nil {
		txt += " · supervision: " + s.Supervision.Header()
	}
	return txt
}

// livenessDetail is doctor's "lock/liveness (C2)" check (same probe
// that status consumes for its header and its JSON daemon field). Task 6
// (req 5): with the daemon down, how long it has been down (same honest source as
// the status header).
func (s DaemonHealth) livenessDetail() string {
	txt := s.Probe.ReasonText()
	if !s.Running {
		txt += " — read states will be UNKNOWN daemon_not_running (C1)"
		if s.DownSinceMS > 0 {
			txt += fmt.Sprintf(" — down for %s (est.: last buffer write, Task 6)", humanAgo(s.DownSinceMS, s.NowMS))
		}
	}
	return txt
}

// freshnessDetail is the DATA part of doctor's "freshness (C1)" check
// (the OK/WARN/INFO state is decided by the caller with Stale() and the
// existence of samples; the text comes from here so the wordings do not diverge).
func (s DaemonHealth) freshnessDetail() string {
	return fmt.Sprintf("last sample %s (within stale_after %s)",
		humanAgo(s.LastSampleMS, s.NowMS), humanDur(s.StaleAfter))
}
