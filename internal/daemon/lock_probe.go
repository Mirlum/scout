// ProbeLock: the state of the daemon lock SEEN FROM THE CLI (§1.4, C2,
// C1): `status`/`doctor` do NOT take the lock — they PROBE it (try
// LOCK_EX|LOCK_NB and release it immediately). If the lock is taken, a live
// process owns it (the kernel releases it when the process dies:
// crash-safe). The PID inside the file tells "live lock but old sample"
// (stale) from "dead PID or orphan lock" (daemon_not_running).
//
// Task 6 (req 1/2): the holder validation compares PID + create_time +
// identity (the name/exe of scout):
//   - dead PID → orphan lock; the kernel ALREADY released the lock, so the
//     start of the daemon RECLAIMS it without intervention (acquireLock only
//     fails if a LIVE process owns it — lock_windows.go/lock_posix.go).
//   - live PID that is NOT scout (reused by another program, with the
//     creation time of the lock as the arbiter) → NOT treated as an active
//     daemon: an honest daemon_not_running (C1). A lock with a live holder
//     is NEVER reclaimed: acquireLock would fail with ErrDaemonEnUso.
//
// meta.daemon_pid is the fallback row queryable WITHOUT the lock (§1.4):
// the CLI reads it from the buffer when the lock does not report.
package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// gopsPidExists: minimal wrapper (ProbeLock isolated from the daemon's
// sampler).
func gopsPidExists(pid int) (bool, error) {
	return gopsprocess.PidExists(int32(pid))
}

// LockProbe is the result of the lock probe (§1.4, C2 + Task 6).
type LockProbe struct {
	Path       string // path of the daemon.lock
	Exists     bool   // the file exists (even if nobody owns it)
	Held       bool   // a LIVE process owns it (the kernel lock)
	HolderPID  int    // PID inside the file (0 = unreadable/absent)
	PIDAlive   bool   // the PID of the file is alive (corroboration; the kernel lock is the truth)
	HolderLine string // content of the file (PID + date + create_time, §1.4)

	// Task 6 (req 2): the create_time of the holder INSIDE the file
	// (0 = the old PID+date format) and the identity validation of the live
	// holder (scout + matching creation time).
	HolderCreateMS int64
	// HolderIdentity: the live holder corresponds to scout AND its creation
	// time matches the one of the lock. holderIndeterminate covers the case
	// "alive but neither name nor exe readable": the kernel lock is still the
	// truth (C2) and Running() does NOT deny the daemon for a blind probe.
	HolderIdentity      bool
	HolderIndeterminate bool
	IdentityNote        string // reason of the failed/inconclusive validation (for ReasonText)
}

// Running tells whether the daemon is alive according to the probe (C1): the
// kernel lock is owned by a live process AND that process corresponds to the
// daemon (validated identity, Task 6 req 2 — a PID reused by another program
// does not pass as an active daemon).
func (p LockProbe) Running() bool {
	return p.Held && p.holderConsistent()
}

func (p LockProbe) holderConsistent() bool {
	if !p.PIDAlive {
		return false // the real holder of the lock is not the PID of the file
	}
	return p.HolderIdentity || p.HolderIndeterminate
}

// ReasonText is the human-readable reason of the state (for status/doctor,
// C1).
func (p LockProbe) ReasonText() string {
	switch {
	case p.Running():
		return fmt.Sprintf("daemon alive (PID %d owns the lock, C2)", p.HolderPID)
	case p.Held && !p.PIDAlive:
		return fmt.Sprintf("lock held by a live process but the PID %d of the file is dead: the holder does not match the lock → daemon_not_running (C1)", p.HolderPID)
	case p.Held && p.PIDAlive:
		return fmt.Sprintf("lock held but the PID %d of the file is NOT a scout daemon (%s) → daemon_not_running (C1)", p.HolderPID, p.IdentityNote)
	case !p.Exists:
		return "no lock file: the daemon is not running (it never started or it was cleaned up)"
	case p.HolderPID > 0 && !p.PIDAlive:
		return fmt.Sprintf("orphan lock: the PID %d of the lock is dead → daemon_not_running (C1)", p.HolderPID)
	case p.HolderPID > 0 && p.PIDAlive:
		return fmt.Sprintf("the PID %d of the lock is alive but does NOT own the lock (%s) → daemon_not_running (C1)", p.HolderPID, p.IdentityNote)
	default:
		return "free lock: no live process owns it → daemon_not_running (C1)"
	}
}

// ProbeLock probes the lock (LOCK_EX|LOCK_NB over ONE byte far from the
// content — the PID text at offset 0 stays readable on Windows, LockFileEx
// works by range). If the lock is acquired, NOBODY owns it and it is
// released immediately.
func ProbeLock(path string) (LockProbe, error) {
	p := LockProbe{Path: path}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		p.Exists = true
		p.HolderLine = strings.TrimSpace(string(b))
		p.HolderPID, p.HolderCreateMS = parseHolder(p.HolderLine)
	case os.IsNotExist(err):
		// No file: the daemon is not running (or the datadir was never
		// created).
		return p, nil
	default:
		return p, fmt.Errorf("daemon: reading lock %s: %w", path, err)
	}
	if p.HolderPID > 0 {
		p.PIDAlive = pidAlive(p.HolderPID)
		if p.PIDAlive {
			p.validateIdentity()
		}
	}

	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		// Without permission to open the lock it cannot be probed; the state
		// of the file is what there is (honest report, ADR-0008).
		return p, fmt.Errorf("daemon: opening lock %s to probe it: %w", path, err)
	}
	defer f.Close()
	if err := lockExclusive(f); err != nil {
		// Taken: a live process owns it (the kernel would have released it
		// when that process died, C2). It is NOT released because it was not
		// taken.
		p.Held = true
		return p, nil
	}
	// Acquired: nobody owned it. Release it immediately (the CLI NEVER keeps
	// the daemon's lock, C2/D5).
	_ = unlockExclusive(f)
	return p, nil
}

// validateIdentity corroborates that the live process of the file's PID IS a
// scout daemon and that its creation time matches the one recorded in the
// lock (Task 6 req 2). Mutually exclusive: HolderIdentity,
// HolderIndeterminate or a rejection note.
func (p *LockProbe) validateIdentity() {
	p.HolderIdentity, p.HolderIndeterminate, p.IdentityNote = validateHolder(p.HolderPID, p.HolderCreateMS, "")
}

// HolderMatches validates (EXPORTED for cli/uninstall: the signalling
// requires the SAME validation as the probe, Task 6 req 2) that the process
// of the PID corresponds to scout and that its create_time matches the one of
// the lock.
// It returns false with a note for the indeterminate case: without a positive
// verification a PID is NEVER signalled (uninstall, never kill an arbitrary
// PID).
func HolderMatches(pid int, createMS int64, self string) (bool, string) {
	ok, indet, note := validateHolder(pid, createMS, self)
	if indet {
		return false, note
	}
	return ok, note
}

// validateHolder validates that the process of the PID corresponds to a scout
// (process name or exe) and, if the lock carries a create_time, that the
// creation time of the process matches (a PID reused by another program does
// NOT pass). self is the exe compared in addition to the name ("" = only the
// name + the exe of the current process). It returns the tri-state verdict:
// identityOK, indeterminate (the name/exe could not be read: the kernel lock
// wins) and a human note of the rejection or the indeterminacy.
func validateHolder(pid int, createMS int64, self string) (identityOK, indeterminate bool, note string) {
	proc, err := gopsprocess.NewProcess(int32(pid))
	if err != nil {
		return false, false, "process dead during the validation"
	}
	if createMS > 0 {
		ct, cerr := proc.CreateTime()
		switch {
		case cerr != nil:
			return false, true, "the create_time of the holder is unreadable (" + cerr.Error() + ")"
		case !createTimeMatches(ct, createMS):
			return false, false, fmt.Sprintf("reused PID: the create_time of the process %d differs from the one of the lock %d (Task 6)", ct, createMS)
		}
	}
	selfExe := self
	if selfExe == "" {
		selfExe, _ = os.Executable()
	}
	if name, nerr := proc.Name(); nerr == nil && strings.TrimSpace(name) != "" {
		n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), ".exe"))
		if n == "scout" || n == filepath.Base(strings.TrimSuffix(selfExe, ".exe")) {
			return true, false, ""
		}
	}
	if exe, eerr := proc.Exe(); eerr == nil && strings.TrimSpace(exe) != "" {
		if sameExe(exe, selfExe) {
			return true, false, ""
		}
		return false, false, "live PID of another program (exe " + exe + ")"
	}
	return false, true, "neither the name nor the exe of the holder is readable"
}

// holderCreateToleranceMS: gopsutil's CreateTime on Linux derives from
// btime + starttime/CLK_TCK and can differ by ±1 s between the writer process
// and the probing process (observed in the Linux container, 2026-12-31). A
// genuine PID reuse is always seconds/minutes away, so ±2 s keeps the guard
// effective while avoiding a false "reused PID" on a live daemon.
const holderCreateToleranceMS = 2000

func createTimeMatches(ct, lockCT int64) bool {
	d := ct - lockCT
	if d < 0 {
		d = -d
	}
	return d <= holderCreateToleranceMS
}

// sameExe compares two exe paths (case-insensitive on Windows, case-sensitive
// on POSIX — the name already covers the renamed binary case, the PATH avoids
// accepting the exe of another program that only shares the basename with
// self).
func sameExe(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// parseHolderPID extracts ONLY the PID of the lock line (compatibility with
// the error messages of acquireLock and the tests of the format).
func parseHolderPID(line string) int {
	pid, _ := parseHolder(line)
	return pid
}

// pidAlive tells whether a PID is alive (gopsutil v4, D3 — pure Go, already
// in the dependency tree for the process corroboration A2).
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	alive, err := gopsPidExists(pid)
	return err == nil && alive
}
