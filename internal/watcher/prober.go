// Process corroboration with gopsutil (D3, A2): slow sampling of the local
// process tree at the HARNESS level ("is there any live process for this
// harness?" — GUARANTEED) and per SESSION only best-effort, ONLY when the
// process cwd allows linking it (R12: if the cwd is unavailable — permissions/OS
// — the per-session association is not emitted and doctor reports it; a
// per-session CRITICAL is NEVER emitted without a verified link). Process
// sampling includes the opencode desktop app (D3: OpenCode.exe).
//
// The cwds read live ONLY in the daemon's memory (never persisted in
// plaintext: a project path always goes through redact/hash, §6.2).

package watcher

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// HarnessProcs is the result of corroborating ONE harness.
type HarnessProcs struct {
	Harness string
	Procs   int      // live harness processes (HARNESS level: guaranteed, A2)
	WithCWD int      // processes with a readable cwd (best-effort)
	CWDs    []string // readable cwds (in memory; the daemon links them per session, A2/R12)
}

// Live reports whether any process of the harness is alive (HARNESS level).
func (h HarnessProcs) Live() bool { return h.Procs > 0 }

// SessionCWDAvailable reports whether the process↔session association is
// available on this OS/sample (doctor reports it, A2: if it is not available,
// the per-session CRITICAL degrades to per-harness corroboration).
func (h HarnessProcs) SessionCWDAvailable() bool { return h.WithCWD > 0 }

// procPatterns are the per-harness corroboration patterns (§2.1/§2.2/§2.3;
// version-tolerant — R15). Substring over the executable name and the
// command line, lowercased:
//   - claude-code: `claude`, `claude.exe`, node …/claude [TO VERIFY]
//   - opencode: opencode-cli.exe / OpenCode.exe / opencode-pty.exe (R15, D3)
//   - hermes: `hermes` process (python; includes `hermes acp`)
var procPatterns = map[string][]string{
	"claude-code": {"claude"},
	"opencode":    {"opencode-cli", "opencode-pty", "opencode"},
	"hermes":      {"hermes"},
	"codex":       {"codex"},
	"antigravity": {"antigravity"},
}

// procIdentity is the cached identity of ONE pid: executable name and command
// line. Both are IMMUTABLE for the life of a process, so a later sample can
// reuse them instead of re-reading them (reading the command line is a PEB
// read per process — the dominant cost of the 15 s corroboration tick, and
// every wake of that tick shows up as idle CPU in the §9.4 budget).
//
// The creation time VALIDATES an entry: the OS reuses PIDs, and a reused PID
// has a different creation time, which misses the cache and forces a fresh
// read. An entry with createTime == 0 (creation time unavailable) never hits.
type procIdentity struct {
	createTime int64
	name       string // lowercased
	cmdline    string // lowercased
}

var (
	identityMu    sync.Mutex
	identityCache = map[int32]procIdentity{}
)

// ProbeProcesses performs ONE sampling of the process tree and returns
// per-harness corroboration (only the requested harnesses). The daemon
// manages the sampling interval (default 15 s, D3).
//
// The sampling reads each process's identity only ONCE per process lifetime
// (procIdentity cache): the enumeration itself is the PID list of the
// platform, not gopsutil's Processes(), which performs an existence check and
// a creation-time read per PID (≈6 syscalls × every process on every tick).
func ProbeProcesses(ctx context.Context, harnesses []string) (map[string]HarnessProcs, error) {
	want := map[string]HarnessProcs{}
	for _, h := range harnesses {
		want[h] = HarnessProcs{Harness: h}
	}
	pids, err := gopsprocess.PidsWithContext(ctx)
	if err != nil {
		return nil, err
	}

	identityMu.Lock()
	defer identityMu.Unlock()
	// The cache is rebuilt on every sample: PIDs of dead processes drop out
	// (bounded memory) and a reused PID misses on the creation time.
	next := make(map[int32]procIdentity, len(pids))
	for _, pid := range pids {
		p := &gopsprocess.Process{Pid: pid}
		ct, cerr := p.CreateTime()
		if cerr != nil {
			// The process died between the enumeration and the open, or the
			// OS denies the handle: it cannot be corroborated this sample.
			continue
		}
		id, ok := identityCache[pid]
		if !ok || id.createTime != ct || id.createTime == 0 {
			// New PID, reused PID, or creation time unavailable: read the
			// identity fresh.
			name, nerr := p.Name()
			if nerr != nil || strings.TrimSpace(name) == "" {
				// Unreadable identity (permissions): skip, do not cache an
				// empty name that would hide a later readable one.
				continue
			}
			cmdline, _ := p.Cmdline()
			id = procIdentity{
				createTime: ct,
				name:       strings.ToLower(name),
				cmdline:    strings.ToLower(cmdline),
			}
		}
		next[pid] = id

		var hits []string
		for harness, pats := range procPatterns {
			if _, ok := want[harness]; !ok {
				continue
			}
			for _, pat := range pats {
				if strings.Contains(id.name, pat) || strings.Contains(id.cmdline, pat) {
					hits = append(hits, harness)
					break
				}
			}
		}
		if len(hits) == 0 {
			continue
		}
		// Desktop app included in the sampling (D3): name matches OpenCode.exe.
		for _, harness := range hits {
			h := want[harness]
			h.Procs++
			// A2/R12: per-process cwd is ONLY best-effort — it may be
			// unavailable (permissions/OS); its availability is reported.
			// The cwd is NEVER cached: unlike name/cmdline it can change
			// (chdir) during the life of the process.
			if cwd, err := p.Cwd(); err == nil && strings.TrimSpace(cwd) != "" {
				h.WithCWD++
				h.CWDs = append(h.CWDs, filepath.ToSlash(cwd))
			}
			want[harness] = h
		}
	}
	identityCache = next
	return want, nil
}

// ProbeIntervalMs is the minimum sampling granularity (D3: default 15 s).
var ProbeIntervalMs = (15 * time.Second).Milliseconds()
