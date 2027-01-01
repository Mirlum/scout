package daemon

// Definition discovery in the daemon (v1.18 — spec «descubrimiento de
// definiciones» adopted, Camino 1/paso 4a): the daemon PERSISTS the discovered
// occurrences on the reconcile cycle so the CLI readers (`status --live`,
// `definitions`) read them from the buffer instead of scanning the filesystem
// every cycle (§9.4 budget).
//
// Design rules:
//   - It runs on runCycle (the reconcile tick, ~60 s + the first cycle), NEVER
//     on the event path: definitions change rarely, and a per-event FS scan
//     would blow the idle budget (§9.4).
//   - NON-FATAL: a definitions failure NEVER aborts the harness cycle (the
//     state report is the contract; the definitions are a bonus). Errors are
//     logged, not returned.
//   - Read-only against the scanned folders (RN-02: it never writes there); it
//     writes ONLY to the buffer's definition tables. The paths/project labels
//     are LOCAL-ONLY (the §9.2 canary sanctions them in definition_occurrences).
//   - The project-scope sources resolve against the KNOWN workdirs (the
//     agent_locations the daemon persists each cycle).

import (
	"context"
	"time"

	"github.com/mirlum/scout/internal/definitions"
	"github.com/mirlum/scout/internal/defsource"
	"github.com/mirlum/scout/internal/store"
)

// scanDefinitions discovers the agent/skill definitions on disk and persists
// their occurrences. It is best-effort: any failure is logged and swallowed
// (the harness cycle continues). Call it AFTER the harness loop (so the
// agent_locations of THIS cycle are already persisted).
func (d *Daemon) scanDefinitions(ctx context.Context, now time.Time) {
	srcFile, err := defsource.Load(d.ps.ConfigDir)
	if err != nil || len(srcFile.Sources) == 0 {
		return // no perimeter declared (or unreadable): nothing to do, never fatal
	}
	// The project-scope sources resolve against the known workdirs.
	locs, lerr := d.store.LoadAgentLocations(ctx)
	if lerr != nil {
		d.log.Logger().Error("daemon: definition scan — reading workdirs", "err", lerr.Error())
		return
	}
	dirSeen := map[string]bool{}
	var workDirs []string
	for _, loc := range locs {
		if loc.WorkingDirectory != "" && !dirSeen[loc.WorkingDirectory] {
			dirSeen[loc.WorkingDirectory] = true
			workDirs = append(workDirs, loc.WorkingDirectory)
		}
	}
	occs, serr := (&definitions.Scanner{Key: d.key, Sources: srcFile.Sources, WorkDirs: workDirs}).Scan()
	if serr != nil {
		d.log.Logger().Error("daemon: definition scan", "err", serr.Error())
		return
	}
	ms := now.UnixMilli()
	rows := make([]store.DefinitionOccurrenceRow, 0, len(occs))
	for _, o := range occs {
		rows = append(rows, store.DefinitionOccurrenceRow{
			Kind: string(o.Kind), Name: o.Name, Path: o.Path, Harness: o.Harness, Scope: o.Scope,
			Project: o.Project, SourcePath: o.SourcePath, Fingerprint: o.Fingerprint,
			SizeBytes: o.SizeBytes, MtimeMS: o.MtimeMS, Certainty: o.Certainty, ReadStatus: string(o.ReadStatus),
			FirstSeen: ms, LastSeen: ms,
		})
	}
	if perr := d.store.PersistDefinitionOccurrences(ctx, rows, ms); perr != nil {
		d.log.Logger().Error("daemon: persisting definitions", "err", perr.Error())
	}
}
