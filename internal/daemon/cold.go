// ColdScan: the cold path sweep (A4, §13, §7): `status` without a buffer
// runs ONE discovery+extraction cycle IN-PROCESS — the SAME pipeline as the
// daemon (manifests → parsers → redact) — but WITHOUT writing anything: no
// buffer (FORBIDDEN from status/doctor/export), no cursors, no outbox (if
// the sweep needs a cursor/state, it lives ONLY in the memory of this call
// and dies with it).
//
// The result arrives ALREADY redacted (everything goes through redact,
// §6.2) and with the states derived from the contract (§1.5). The
// presentation re-evaluation (UNKNOWN daemon_not_running: with no live
// daemon NO reading shows an eternal OK, C1) is done by the caller in
// internal/cli.
package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mirlum/scout/internal/agentloc"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/watcher"
)

// ColdOptions parametrizes the cold sweep.
type ColdOptions struct {
	Paths   *paths.PathSet // required (datadir/hashkey/manifests.d)
	Config  *config.Config // nil = the design defaults
	Timeout time.Duration  // sweep limit (config: status.cold_scan_timeout, A4)
	Log     *logging.Sink  // optional: the cold path notice goes to the log; the CLI prints the notice to the user
}

// ColdHarness is the result of the sweep of ONE harness (in memory; never
// persisted).
type ColdHarness struct {
	Harness  string
	Strategy string
	Roots    []string // resolved paths with data on this OS (§2.0)

	Samples []model.Sample      // ALREADY redacted and validated (the parsers' boundary)
	Agents  []parse.AgentRecord // with parent_agent_id resolved (D6/X2)

	// Locations (v1.6, point 3): the agent's clear-text location ONLY in the
	// memory of the sweep (the cold path persists NOTHING, A4) — the local
	// status presentation shows it; --json only carries it with --with-paths.
	// Origin: session_v2.directory (O1) / the cwd of the JSONL (H3).
	Locations []ColdLocation

	SchemaHash       string
	SchemaKnown      bool
	SchemaIssue      model.StatusReason // "" | schema_drift | schema_unverified (A1)
	SourceUnreadable bool
	UnreadableDetail string // diagnostic in memory, without content (D1)

	Errors []string // scan errors (they do not abort the sweep: honest UNKNOWN, ADR-0008)
}

// ColdLocation is the in-memory location of ONE agent of the cold path
// (v1.6: session_v2.directory, O1 / the cwd of the JSONL, H3 — NEVER a path
// reconstructed from the slug, R5).
type ColdLocation struct {
	AgentID          string
	WorkingDirectory string
	DisplayName      string
	// Title is the LOCAL-ONLY real session title (v1.7, Antigravity): shown
	// only in the local status table, never in --json.
	Title string
	// Subagent is the LOCAL-ONLY verified subagent display name (v1.8,
	// Antigravity link descriptor role/typeName, pattern-redacted): shown
	// only in the local table label, never in --json.
	Subagent string
}

// ColdResult is the complete result of the cold sweep.
type ColdResult struct {
	Harnesses []ColdHarness
	Elapsed   time.Duration
	TimedOut  bool // the config limit cut the sweep short (§13: target < 30 s)
}

// InstalledCount counts the harnesses with data (D3).
func (r *ColdResult) InstalledCount() int {
	n := 0
	for _, h := range r.Harnesses {
		if len(h.Roots) > 0 {
			n++
		}
	}
	return n
}

// SampleCount counts the samples found.
func (r *ColdResult) SampleCount() int {
	n := 0
	for _, h := range r.Harnesses {
		n += len(h.Samples)
	}
	return n
}

// ColdScan runs the one-shot sweep WITHOUT persisting ANYTHING (A4). The
// time limit applies between targets: an individual file is read in
// streaming (R13a) and is not interrupted half way; the clean cut is per
// source.
func ColdScan(ctx context.Context, opts ColdOptions) (*ColdResult, error) {
	if opts.Paths == nil {
		return nil, fmt.Errorf("daemon: ColdScan requires Paths (the user datadir)")
	}
	ps := *opts.Paths
	cfg := config.Defaults()
	if opts.Config != nil {
		cfg = *opts.Config
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = cfg.Status.ColdScanTimeout.D()
	}

	// The local hash key (§6.2): it is created on the first use (scout's OWN
	// state in ITS datadir — never in the tree of a harness, principle 1) so
	// that the project_hash of the cold path are STABLE across runs.
	// DOCUMENTED DEVIATION from the §6.2 rule ("the key is generated on the
	// first start of the DAEMON"): the cold path of status also generates
	// hash.key on the first use — without it, two cold runs would produce
	// different project_hash and the local correlation would disappear;
	// NOTHING else is written here (no buffer, no cursors, no outbox).
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}

	pipelines, errs, err := buildPipelines(ps, key, parseThresholdsOf(cfg))
	if err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}

	start := time.Now()
	res := &ColdResult{}
	// Manifest LOAD errors (§3.1: they disable only that harness): the cold
	// sweep reports them honestly as harnesses without a scan.
	for file, e := range errs {
		if e == nil {
			continue
		}
		res.Harnesses = append(res.Harnesses, ColdHarness{
			Harness: file, // file name (load) or harness (build) — see buildPipelines
			Errors:  []string{e.Error()},
		})
	}

	scanCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	now := time.Now()
	for _, hp := range pipelines {
		if !hp.installed {
			continue // D3: without data there is nothing to sweep (doctor lists it)
		}
		ch := ColdHarness{Harness: hp.man.Harness, Strategy: hp.man.Strategy, Roots: hp.roots}
		switch hp.man.Strategy {
		case parse.StrategySQLiteTableScan:
			for _, root := range hp.roots {
				if scanCtx.Err() != nil {
					ch.Errors = append(ch.Errors, "sweep interrupted by the time limit (A4)")
					break
				}
				sr, err := hp.sqlite.Scan(scanCtx, root, now, hp.redactor,
					parse.ScanOptions{KnownSchemaHashes: KnownSchemaHashes})
				if err != nil {
					ch.Errors = append(ch.Errors, fmt.Sprintf("%s: %v", hp.man.Harness, err))
					continue
				}
				absorbSQLite(&ch, sr)
			}
		case parse.StrategyJSONLLineSchema:
			for _, root := range hp.roots {
				for _, slugDir := range targetsOfRoot(hp, root) {
					if scanCtx.Err() != nil {
						ch.Errors = append(ch.Errors, "sweep interrupted by the time limit (A4)")
						break
					}
					jr, err := hp.jsonl.Scan(slugDir, now, hp.redactor,
						parse.JSONLScanOptions{KnownSchemaHashes: KnownSchemaHashes})
					if err != nil {
						ch.Errors = append(ch.Errors, fmt.Sprintf("%s: %v", hp.man.Harness, err))
						continue
					}
					absorbJSONL(&ch, jr)
				}
			}
		case parse.StrategyJSONLBrain:
			for _, root := range hp.roots {
				if scanCtx.Err() != nil {
					ch.Errors = append(ch.Errors, "sweep interrupted by the time limit (A4)")
					break
				}
				br, err := hp.brain.Scan(root, now, hp.redactor,
					parse.JSONLBrainScanOptions{KnownSchemaHashes: KnownSchemaHashes})
				if err != nil {
					ch.Errors = append(ch.Errors, fmt.Sprintf("%s: %v", hp.man.Harness, err))
					continue
				}
				absorbBrain(&ch, br)
			}
		case parse.StrategyJSONLRollout:
			for _, root := range hp.roots {
				if scanCtx.Err() != nil {
					ch.Errors = append(ch.Errors, "sweep interrupted by the time limit (A4)")
					break
				}
				rr, err := hp.rollout.Scan(root, now, hp.redactor,
					parse.JSONLRolloutScanOptions{KnownSchemaHashes: KnownSchemaHashes})
				if err != nil {
					ch.Errors = append(ch.Errors, fmt.Sprintf("%s: %v", hp.man.Harness, err))
					continue
				}
				absorbRollout(&ch, rr)
			}
		default:
			// json_dir_scan: COMPATIBILITY strategy (D2) — no passes.
		}
		res.Harnesses = append(res.Harnesses, ch)
		if scanCtx.Err() != nil {
			break
		}
	}
	res.Elapsed = time.Since(start)
	res.TimedOut = scanCtx.Err() != nil
	return res, nil
}

// absorbBrain adds the result of a jsonl_brain scan to the cold harness.
func absorbBrain(ch *ColdHarness, br *parse.JSONLBrainScanResult) {
	ch.Samples = append(ch.Samples, br.Samples...)
	ch.Agents = append(ch.Agents, br.Agents...)
	// Locations/titles/subagent names (v1.7/v1.8): LOCAL-ONLY, in memory of
	// this sweep only. Title and subagent name are pattern-redacted like the
	// hot path (content/descriptor-derived text may carry secrets).
	for _, f := range br.Files {
		ws := strings.TrimSpace(f.Workspace)
		title := strings.TrimSpace(f.Title)
		sub := strings.TrimSpace(f.Subagent)
		if ws == "" && title == "" && sub == "" {
			continue
		}
		if title != "" {
			title = redact.PatternRedact(title)
		}
		if sub != "" {
			sub = redact.PatternRedact(sub)
		}
		ch.Locations = append(ch.Locations, ColdLocation{
			AgentID:          f.AgentID,
			WorkingDirectory: ws,
			DisplayName:      agentloc.Display(ws, f.AgentID),
			Title:            title,
			Subagent:         sub,
		})
	}
	if br.SchemaHash != "" {
		ch.SchemaHash = br.SchemaHash
		ch.SchemaKnown = br.SchemaKnown
	}
	if br.SchemaIssue != "" {
		ch.SchemaIssue = br.SchemaIssue
	}
	if br.SourceUnreadable {
		ch.SourceUnreadable = true
		if br.UnreadableDetail != "" {
			ch.UnreadableDetail = br.UnreadableDetail
		}
	}
}

// absorbRollout adds the result of a jsonl_rollout scan to the cold harness.
func absorbRollout(ch *ColdHarness, rr *parse.JSONLRolloutScanResult) {
	ch.Samples = append(ch.Samples, rr.Samples...)
	ch.Agents = append(ch.Agents, rr.Agents...)
	// Locations/titles/subagent names: LOCAL-ONLY, in memory of this sweep
	// only. Title and subagent name are pattern-redacted like the hot path.
	for _, f := range rr.Files {
		ws := strings.TrimSpace(f.Workspace)
		title := strings.TrimSpace(f.Title)
		sub := strings.TrimSpace(f.Subagent)
		if ws == "" && title == "" && sub == "" {
			continue
		}
		if title != "" {
			title = redact.PatternRedact(title)
		}
		if sub != "" {
			sub = redact.PatternRedact(sub)
		}
		ch.Locations = append(ch.Locations, ColdLocation{
			AgentID:          f.AgentID,
			WorkingDirectory: ws,
			DisplayName:      agentloc.Display(ws, f.AgentID),
			Title:            title,
			Subagent:         sub,
		})
	}
	if rr.SchemaHash != "" {
		ch.SchemaHash = rr.SchemaHash
		ch.SchemaKnown = rr.SchemaKnown
	}
	if rr.SchemaIssue != "" {
		ch.SchemaIssue = rr.SchemaIssue
	}
	if rr.SourceUnreadable {
		ch.SourceUnreadable = true
		if rr.UnreadableDetail != "" {
			ch.UnreadableDetail = rr.UnreadableDetail
		}
	}
}

// targetsOfRoot replicates the targets of the resident cycle (D9): it reuses
// watcher.Targets (jsonl → slug dirs; sqlite → the root). The cold path does
// NOT start fsnotify: it only asks for the list of targets once.
func targetsOfRoot(hp *harnessPipeline, root string) []string {
	return watcher.Targets(watcher.Root{Dir: root, Harness: hp.man.Harness, Strategy: hp.man.Strategy})
}

// absorbSQLite adds the result of a sqlite scan to the cold harness (the
// Sample/AgentRecord already went through redact — nothing is re-redacted).
func absorbSQLite(ch *ColdHarness, sr *parse.SQLiteScanResult) {
	ch.Samples = append(ch.Samples, sr.Samples...)
	ch.Agents = append(ch.Agents, sr.Agents...)
	// Locations (v1.6): res.Sessions/res.Agents index-aligned; the
	// clear-text path lives ONLY in the memory of this sweep (the cold path
	// does not write).
	for i := range sr.Sessions {
		dir := sr.Sessions[i].Directory
		if strings.TrimSpace(dir) == "" {
			continue // "(unknown)" is a presentation detail (R5)
		}
		ch.Locations = append(ch.Locations, ColdLocation{
			AgentID:          sr.Agents[i].AgentID,
			WorkingDirectory: dir,
			DisplayName:      agentloc.Display(dir, sr.Agents[i].AgentID),
		})
	}
	if sr.SchemaHash != "" {
		ch.SchemaHash = sr.SchemaHash
		ch.SchemaKnown = sr.SchemaKnown
	}
	if sr.SchemaIssue != "" {
		ch.SchemaIssue = sr.SchemaIssue
	}
	if sr.SourceUnreadable {
		ch.SourceUnreadable = true
		if sr.UnreadableDetail != "" {
			ch.UnreadableDetail = sr.UnreadableDetail
		}
	}
}

// absorbJSONL adds the result of a jsonl scan to the cold harness.
func absorbJSONL(ch *ColdHarness, jr *parse.JSONLScanResult) {
	ch.Samples = append(ch.Samples, jr.Samples...)
	ch.Agents = append(ch.Agents, jr.Agents...)
	// Locations (v1.6): the cwd of the lines (H3) ONLY in the memory of this
	// sweep; a source without a cwd → no location (R5: never from the slug).
	for _, f := range jr.Files {
		st := jr.States[f.Fuente]
		if st == nil || strings.TrimSpace(st.CWD) == "" {
			continue
		}
		ch.Locations = append(ch.Locations, ColdLocation{
			AgentID:          f.AgentID,
			WorkingDirectory: st.CWD,
			DisplayName:      agentloc.Display(st.CWD, f.AgentID),
		})
	}
	if jr.SchemaHash != "" {
		ch.SchemaHash = jr.SchemaHash
		ch.SchemaKnown = jr.SchemaKnown
	}
	if jr.SchemaIssue != "" {
		ch.SchemaIssue = jr.SchemaIssue
	}
	if jr.SourceUnreadable {
		ch.SourceUnreadable = true
		if jr.UnreadableDetail != "" {
			ch.UnreadableDetail = jr.UnreadableDetail
		}
	}
}
