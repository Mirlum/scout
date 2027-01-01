// `scout doctor` (§7 + risks R8/R12, §2.5, A1/D2-G2, C1 — step 5 §12):
// active checks with state OK/WARN/FAIL/INFO, grouped:
//
//	paths: datadir/configdir/manifests.d resolved per OS + real write.
//	hash.key: existence, length, permissions (0600/DACL, §6.2) and fingerprint vs
//	  meta.hash_key_id (R8: mismatch → FAIL with the explanation of the loss of
//	  project_hash correlation).
//	daemon: lock/liveness (C2) and sample freshness (C1) — reports
//	  daemon_not_running and stale here too.
//	manifests: embedded load + manifests.d (ADR-0007) and certification of the
//	  observed shape vs fixture hashes (A1, v1.17): the hash is AUDIT
//	  information — states come from mechanically verified data (critical
//	  columns present + clean read); an uncertified shape is reported HERE as
//	  "format not certified" until a real capture registers its hash.
//	sources: for each manifest, resolved roots: accessibility and the
//	  THREE .db/-wal/-shm files for SQLite (D2/G2: -wal without -shm → WARN
//	  with the explanation of the closed harness).
//	processes: availability of the corroboration (R12: if the cwd is not
//	  available → WARN with what is lost) and processes seen per harness.
//	rlimit: RLIMIT_NOFILE on POSIX (§2.5/R3); N/A on Windows.
//	buffer: health (WAL, size vs disk cap §5, retention, outbox).
//	privacy (--privacy): current allowlist, hashed fields, fingerprint and an
//	  attrs sample for audit (§6.2).
//
// Exit 3 if there are FAILs (§7: "critical verification pending items").
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/defsource"
	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
	"github.com/mirlum/scout/internal/watcher"
	"github.com/spf13/cobra"
)

// CheckState of doctor's checks.
type CheckState string

const (
	CheckOK   CheckState = "OK"
	CheckWARN CheckState = "WARN"
	CheckFAIL CheckState = "FAIL"
	CheckINFO CheckState = "INFO"
)

// Check is ONE doctor verification (group + name identify it).
type Check struct {
	Group  string     `json:"group"`
	Name   string     `json:"name"`
	State  CheckState `json:"state"`
	Detail string     `json:"detail"`
}

// DoctorOptions parameterizes doctor.
type DoctorOptions struct {
	JSON    bool
	Privacy bool
}

func newDoctorCmd() *cobra.Command {
	var opts DoctorOptions
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Active checks of the environment, manifests, sources, hash key and buffer (§7)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			opts.JSON, _ = c.Flags().GetBool("json")
			opts.Privacy, _ = c.Flags().GetBool("privacy")
			// UNIQUE color mechanism (color.go), shared with status.
			setupColorMode(c, cfg, os.Stdout)
			checks, exit, err := runDoctor(c.Context(), ps, cfg, opts)
			if err != nil {
				return err
			}
			renderDoctor(os.Stdout, checks, opts)
			if exit == 3 {
				return ErrExit3
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&opts.Privacy, "privacy", false, "print the current allowlist, hashed fields, hash_key_id fingerprint and an attrs sample (§6.2)")
	return cmd
}

// checkBuilder accumulates checks with a FAIL count.
type checkBuilder struct {
	checks []Check
	fails  int
}

func (b *checkBuilder) add(group, name string, state CheckState, detail string) {
	b.checks = append(b.checks, Check{Group: group, Name: name, State: state, Detail: detail})
	if state == CheckFAIL {
		b.fails++
	}
}

// runDoctor runs all the checks (returns checks and exit code).
func runDoctor(ctx context.Context, ps paths.PathSet, cfg config.Config, opts DoctorOptions) ([]Check, int, error) {
	b := &checkBuilder{}
	now := time.Now()

	bufferExists := fileExists(ps.Buffer)
	var (
		meta map[string]string
		st   *store.Store
	)
	if bufferExists {
		var err error
		st, err = store.Open(ps.Buffer, store.ModeReadOnly)
		if err != nil {
			// The buffer exists but cannot be opened: FAIL with the store's clear
			// message (future version, permissions D2...). The rest of the buffer
			// checks are honestly skipped.
			b.add("buffer", "readonly open (D5)", CheckFAIL, err.Error())
			bufferExists = false
		} else {
			defer st.Close()
			if meta, err = st.MetaAll(ctx); err != nil {
				return nil, 1, fmt.Errorf("doctor: reading meta: %w", err)
			}
		}
	}

	checkPaths(b, ps, cfg)
	checkHashKey(b, ps, meta, bufferExists)
	checkDaemon(b, ps, cfg, st, now)
	checkManifests(b, ps, st)
	checkSources(b, cfg)
	checkDefinitions(ctx, b, ps, st)
	checkProcesses(ctx, b, st)
	checkNOFILE(b)
	checkBuffer(b, ps, cfg, st, now, meta)
	checkCentral(ctx, b, ps, cfg, st, now)
	if opts.Privacy {
		checkPrivacy(ctx, b, ps, cfg, st)
	}

	exit := 0
	if b.fails > 0 {
		exit = 3 // §7: critical pending items / FAIL → exit 3
	}
	return b.checks, exit, nil
}

// ---------------------------------------------------------------- paths

func checkPaths(b *checkBuilder, ps paths.PathSet, cfg config.Config) {
	g := "paths"
	// datadir: resolved and WRITABLE (real test with a temporary file
	// inside scout's OWN datadir, principle 1).
	if st, err := os.Stat(ps.Datadir); err != nil || !st.IsDir() {
		b.add(g, "datadir", CheckWARN, ps.Datadir+" does not exist yet (the first `scout watch` creates it)")
	} else if err := probeWritableFile(ps.Datadir); err != nil {
		b.add(g, "datadir", CheckFAIL, ps.Datadir+" has no write permission: "+err.Error())
	} else {
		b.add(g, "datadir", CheckOK, ps.Datadir+" resolved and writable")
	}
	// configdir: its absence is NOT an error (design defaults, D8).
	if st, err := os.Stat(ps.ConfigDir); err != nil || !st.IsDir() {
		b.add(g, "configdir", CheckINFO, ps.ConfigDir+" does not exist — no config: design defaults (D8)")
	} else {
		b.add(g, "configdir", CheckOK, ps.ConfigDir+" resolved")
	}
	// manifests.d (ADR-0007).
	if st, err := os.Stat(ps.ManifestsD); err != nil || !st.IsDir() {
		b.add(g, "manifests.d", CheckINFO, ps.ManifestsD+" does not exist — only embedded manifests (ADR-0007)")
	} else {
		b.add(g, "manifests.d", CheckOK, ps.ManifestsD+" present (overrides active, ADR-0007)")
	}
}

// ---------------------------------------------------------------- hash.key (R8)

func checkHashKey(b *checkBuilder, ps paths.PathSet, meta map[string]string, bufferExists bool) {
	g := "hash.key"
	key, err := redactLoad(ps.HashKey)
	switch {
	case err == nil:
		b.add(g, "existence/length", CheckOK, ps.HashKey+" (32 bytes, §6.2)")
	case err == errNoKey:
		b.add(g, "existence/length", CheckWARN, ps.HashKey+" does not exist yet (the daemon's first start generates it)")
	case err != nil:
		b.add(g, "existence/length", CheckFAIL, err.Error())
	default:
		b.add(g, "existence/length", CheckFAIL, "unrecognized key state")
	}
	if err != nil {
		return // no key means nothing else to check here
	}
	if ok, detail := keyPermsOK(ps.HashKey); ok {
		b.add(g, "permissions", CheckOK, detail)
	} else {
		b.add(g, "permissions", CheckWARN, detail)
	}
	// Fingerprint vs meta.hash_key_id (R8): if it does not match, existing
	// project_hash values stopped correlating (irrecoverable by design: the key
	// never leaves the host).
	if !bufferExists {
		b.add(g, "fingerprint (R8)", CheckINFO, "no buffer: no meta.hash_key_id to compare against")
		return
	}
	want := meta["hash_key_id"]
	got := key.Fingerprint()
	switch {
	case want == "":
		b.add(g, "fingerprint (R8)", CheckWARN, "meta.hash_key_id missing: the buffer does not record the key that generated its project_hash (R8)")
	case want != got:
		b.add(g, "fingerprint (R8)", CheckFAIL, fmt.Sprintf(
			"the fingerprint of hash.key (%s) does NOT match meta.hash_key_id (%s): existing project_hash values are no longer correlatable — the same project will appear as a different project and historical continuity is irrecoverable by design (the key never leaves the host, R8/§6.2)",
			got, want))
	default:
		b.add(g, "fingerprint (R8)", CheckOK, "fingerprint "+got+" matches meta.hash_key_id (R8: local correlation intact)")
	}
}

// ---------------------------------------------------------------- daemon (C2/C1)

// checkDaemon evaluates the daemon's health (C2/C1) via DaemonHealth (health.go):
// the SAME logic `status` consumes for its header and its daemon
// field (unification: not two diagnosis logics).
func checkDaemon(b *checkBuilder, ps paths.PathSet, cfg config.Config, st *store.Store, now time.Time) {
	g := "daemon"
	// Freshness (C1): the buffer's last sample vs stale_after (the input of
	// the shared diagnosis).
	var newest int64
	samples := 0
	inventoryOK := true
	if st != nil {
		views, err := st.LoadAgentViews(context.Background())
		if err != nil {
			b.add(g, "freshness (C1)", CheckWARN, "inventory unreadable: "+err.Error())
			inventoryOK = false
		} else {
			for _, v := range views {
				if v.SampleTS > newest {
					newest = v.SampleTS
				}
				if v.HasSample {
					samples++
				}
			}
		}
	}
	// Task 6 (req 5): supervision is probed ONCE and enters the shared
	// diagnosis (its own check below; here it feeds the daemon's header).
	sup := probeSupervision()
	health, err := probeDaemonHealth(ps, cfg, now, newest, sup)
	switch {
	case err != nil:
		b.add(g, "lock/liveness (C2)", CheckWARN, "probe not available: "+err.Error())
	case health.Running:
		b.add(g, "lock/liveness (C2)", CheckOK, health.livenessDetail())
	default:
		b.add(g, "lock/liveness (C2)", CheckWARN, health.livenessDetail())
	}
	// Freshness (C1) — the SAME Stale() evaluation as status/evaluateStateInRead.
	switch {
	case st == nil:
		b.add(g, "freshness (C1)", CheckINFO, "no buffer: no samples to evaluate")
	case !inventoryOK:
		// already reported above (the inventory WARN)
	case samples == 0:
		b.add(g, "freshness (C1)", CheckINFO, "the buffer has no samples yet (run `scout watch --once` or the daemon)")
	case health.Stale():
		b.add(g, "freshness (C1)", CheckWARN, fmt.Sprintf("the last sample is older than stale_after (%s): read states will be UNKNOWN stale (C1) — run the daemon to refresh", humanDur(health.StaleAfter)))
	default:
		// humanAgo already composes "X ago" — do not repeat it here (real output:
		// "last sample 4m ago", not "ago ago 4m").
		b.add(g, "freshness (C1)", CheckOK, health.freshnessDetail())
	}
	// Task 6 (req 5): new SUPERVISION check — is supervision
	// installed (with automatic restart)? The check state depends on
	// whether there was a daemon (lock/buffer) to require it.
	checkSupervision(b, ps, health)
}

// checkSupervision (Task 6, req 5): doctor's supervision check
// (install configures it in the user's task/unit/plist; it is never
// duplicated). With a running daemon and no supervision it is INFO (legitimate
// state — decided with install); with a down daemon and no supervision it is an
// actionable WARN: nobody will relaunch it.
func checkSupervision(b *checkBuilder, ps paths.PathSet, health DaemonHealth) {
	g := "supervision (Task 6)"
	s := health.Supervision
	if s == nil {
		b.add(g, "state", CheckINFO, "supervision not probed")
		return
	}
	// Was there a daemon here? (existing lock or buffer — InstallFlujoIntegrado
	// does not require a previous install to run `watch` by hand).
	hadDaemon := fileExists(ps.DaemonLock) || fileExists(ps.Buffer)
	switch {
	case s.Err != "":
		b.add(g, "state", CheckWARN, "probe not available: "+s.Err)
	case s.Installed && s.Restart:
		b.add(g, "state", CheckOK, s.Detail)
	case s.Installed:
		b.add(g, "state", CheckWARN, s.Detail)
	case hadDaemon:
		b.add(g, "state", CheckWARN, s.Detail+" — the daemon does NOT relaunch itself if it dies (Task 6: `scout install` configures it)")
	default:
		b.add(g, "state", CheckINFO, s.Detail)
	}
}

// ---------------------------------------------------------------- manifests (A1)

func checkManifests(b *checkBuilder, ps paths.PathSet, st *store.Store) {
	g := "manifests"
	embedded, errs, err := manifest.LoadEmbedded()
	if err != nil {
		b.add(g, "embedded load", CheckFAIL, err.Error())
		return
	}
	b.add(g, "embedded load", CheckOK, fmt.Sprintf("%d embedded manifests", len(embedded)))
	// Overrides (ADR-0007): an invalid manifest disables only that harness.
	if st0, err := os.Stat(ps.ManifestsD); err == nil && st0.IsDir() {
		if over, oerrs, oerr := manifest.LoadAll(os.DirFS(ps.ManifestsD), "."); oerr != nil {
			b.add(g, "overrides manifests.d", CheckWARN, oerr.Error())
		} else {
			for f, e := range oerrs {
				b.add(g, "override "+f, CheckFAIL, e.Error())
			}
			for h := range over {
				embedded[h] = over[h]
			}
			b.add(g, "overrides manifests.d", CheckOK, fmt.Sprintf("%d override(s) applied", len(over)))
		}
	}
	_ = errs

	// Verification of the observed shape vs fixture hashes (A1, §9.5).
	var obs []store.SchemaObsRow
	if st != nil {
		var err error
		obs, err = st.LoadSchemaObservations(context.Background())
		if err != nil {
			b.add(g, "schema_observations", CheckWARN, "unreadable: "+err.Error())
			obs = nil
		}
	}
	obsByHarness := map[string]store.SchemaObsRow{}
	for _, o := range obs {
		if prev, ok := obsByHarness[o.Harness]; !ok || o.LastSeen > prev.LastSeen {
			obsByHarness[o.Harness] = o
		}
	}

	harnesses := make([]string, 0, len(embedded))
	for h := range embedded {
		harnesses = append(harnesses, h)
	}
	sort.Strings(harnesses)
	for _, h := range harnesses {
		m := embedded[h]
		obs, observed := obsByHarness[h]
		name := h + " (" + m.Strategy + ")"
		switch {
		case !observed && st == nil:
			b.add(g, name, CheckINFO, "no buffer: no schema observation yet (run watch to sample)")
		case !observed:
			b.add(g, name, CheckWARN, "no schema observation in the buffer (A1): run `scout watch --once`")
		case obs.SchemaHash == "" && obs.SampleUnknown > 0:
			b.add(g, name, CheckWARN, "unreadable shape recorded (A1): sample_unknown="+fmt.Sprint(obs.SampleUnknown))
		case daemonHashKnown(obs.SchemaHash):
			b.add(g, name, CheckOK, fmt.Sprintf("schema verified against real host fixtures (A1, hash %s…)", shortHash(obs.SchemaHash)))
		default:
			// v1.17: an unknown hash is CERTIFICATION information, not a state
			// gate — the states come from mechanically verified data (critical
			// columns present + clean read). The gap stays visible HERE (the
			// technical report) until a real capture certifies the shape.
			b.add(g, name, CheckWARN, fmt.Sprintf("format not certified: hash %s… is not a verified fixture — states come from mechanically verified data; register a real capture to certify (§9.5, v1.17)", shortHash(obs.SchemaHash)))
		}
		// Declared uncertainties of the design (§12 ORD, §2.3): the host does not
		// have claude-code (manifest already verified with a real capture) and hermes comes later.
		switch h {
		case "claude-code":
			b.add(g, h+" note", CheckWARN, "verified with real capture 2.1.347 (2026-12-15); subagents/tool_result/resume remain documentary (§12 step 7)")
		case "hermes":
			b.add(g, h+" note", CheckWARN, "placeholder manifest (§2.3): verify pending — construction deferred to the next milestone (§12)")
		case "antigravity":
			b.add(g, h+" note", CheckWARN, "jsonl transcript source (§2.4); title/workspace from agyhub_summaries_proto.pb (LOCAL-ONLY) and model from conversations/<uuid>.db gen_metadata when present — .pb-only conversations stay model UNKNOWN; cost_source: none")
		case "codex":
			b.add(g, h+" note", CheckWARN, "jsonl_rollout source (~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl; capture 0.180.0, 2026-12-31); title from state_5.sqlite threads.title (LOCAL-ONLY); compressed .jsonl.zst skipped; cost_source: none")
		}
	}
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// daemonHashKnown reports whether an observed schema hash is a REAL validated
// fixture (A1: the list lives in daemon.KnownSchemaHashes).
func daemonHashKnown(hash string) bool {
	_, ok := daemon.KnownSchemaHashes[hash]
	return ok
}

// ---------------------------------------------------------------- sources (D2/G2)

func checkSources(b *checkBuilder, cfg config.Config) {
	g := "sources"
	embedded, errs, err := manifest.LoadEmbedded()
	if err != nil {
		b.add(g, "manifest load", CheckFAIL, err.Error())
		return
	}
	for f, e := range errs {
		b.add(g, "manifest "+f, CheckFAIL, e.Error())
	}
	harnesses := make([]string, 0, len(embedded))
	for h := range embedded {
		harnesses = append(harnesses, h)
	}
	sort.Strings(harnesses)
	for _, h := range harnesses {
		m := embedded[h]
		roots := resolveForOS(m)
		if len(roots) == 0 {
			b.add(g, h, CheckINFO, "no resolved paths for this OS (§2.0): not_installed for the harness")
			continue
		}
		for _, root := range roots {
			if err := readableDir(root); err != nil {
				if os.IsNotExist(err) {
					// §2.0/D3: the path resolves but there is no data —
					// harness.not_installed for this OS, not an error.
					b.add(g, h+" "+baseOf(root), CheckINFO, "no data in "+baseOf(root)+": not_installed (§2.0/D3)")
				} else {
					b.add(g, h+" "+baseOf(root), CheckWARN, "root not listable (R2): "+err.Error())
				}
				continue
			}
			if m.Strategy == manifest.StrategySQLiteTableScan {
				checkSQLiteSource(b, g, h, root, dbFileOfManifest(m))
				continue
			}
			n := countSubDirs(root)
			b.add(g, h+" "+baseOf(root), CheckOK, fmt.Sprintf("root accessible (%d project/session dirs, D9)", n))
		}
	}
}

// ---------------------------------------------------------------- definitions (v1.18)

// checkDefinitions reports the definition-discovery state (spec «descubrimiento
// de definiciones» v0.1, adopted v1.18): the declared perimeter (sources.toml),
// the occurrences the daemon persisted, the CANDIDATES and unreadable ones (RN-06
// honesty) and the detected MOVES (the anti-evasion signal). It never FAILS the
// doctor — discovery is a bonus; the state report is the contract.
func checkDefinitions(ctx context.Context, b *checkBuilder, ps paths.PathSet, st *store.Store) {
	g := "definitions"
	srcFile, err := defsource.Load(ps.ConfigDir)
	if err != nil {
		b.add(g, "sources", CheckWARN, "sources.toml unreadable: "+err.Error())
		return
	}
	if len(srcFile.Sources) == 0 {
		b.add(g, "sources", CheckINFO, "no definition sources declared — scout reads nothing until you add one (`scout sources add --kind agent --path <folder>`)")
		return
	}
	b.add(g, "sources", CheckOK, fmt.Sprintf("%d declared source(s) (sources.toml — the audit perimeter)", len(srcFile.Sources)))
	if st == nil {
		b.add(g, "occurrences", CheckINFO, "no buffer: the daemon has not scanned/persisted definitions yet (`scout watch`)")
		return
	}
	occs, err := st.LoadDefinitionOccurrences(ctx)
	if err != nil {
		b.add(g, "occurrences", CheckWARN, "occurrences unreadable: "+err.Error())
		return
	}
	if len(occs) == 0 {
		b.add(g, "occurrences", CheckINFO, "no occurrences persisted yet (the daemon scans on the reconcile cycle, ~60s)")
		return
	}
	var candidates, unreadable int
	for _, o := range occs {
		switch o.ReadStatus {
		case "candidate":
			candidates++
		case "unreadable", "too_large":
			unreadable++
		}
	}
	b.add(g, "occurrences", CheckOK, fmt.Sprintf("%d definition(s) discovered and persisted (%d candidate, %d unreadable)", len(occs), candidates, unreadable))
	if candidates > 0 {
		b.add(g, "candidates", CheckWARN, fmt.Sprintf("%d candidate definition(s) need confirmation (malformed frontmatter — `scout definitions`)", candidates))
	}
	if unreadable > 0 {
		b.add(g, "unreadable", CheckWARN, fmt.Sprintf("%d occurrence(s) unreadable or over the size cap (permissions / too large)", unreadable))
	}
	moves, _ := st.LoadDefinitionMoves(ctx)
	if len(moves) > 0 {
		b.add(g, "moves", CheckWARN, fmt.Sprintf("%d move(s): the same fingerprint at a NEW path (a definition was moved — `scout definitions`)", len(moves)))
	} else {
		b.add(g, "moves", CheckOK, "no moves detected")
	}
}

// checkSQLiteSource verifies the DB and its sidecars (D2/G2): the THREE files
// .db/-wal/-shm readable to read a live WAL DB; -wal WITHOUT -shm → WARN
// (closed harness: recent data lives ONLY in the WAL and a readonly
// reader cannot open WAL without a wal-index — the -shm is never recovered).
func checkSQLiteSource(b *checkBuilder, g, harness, root, dbFile string) {
	if dbFile == "" {
		dbFile = "opencode.db" // §3.3 default; a sqlite manifest without params.db already failed at load
	}
	dbPath := joinPath(root, dbFile)
	if err := readableFile(dbPath); err != nil {
		if os.IsNotExist(err) {
			b.add(g, harness+" "+dbFile, CheckINFO, "no "+dbFile+" in the root: install without data (D3)")
		} else {
			b.add(g, harness+" "+dbFile, CheckWARN, "DB unreadable (R2): "+err.Error())
		}
		return
	}
	wal, shm := dbPath+"-wal", dbPath+"-shm"
	walOK := readableFile(wal) == nil
	shmOK := readableFile(shm) == nil
	walExists := fileExists(wal)
	shmExists := fileExists(shm)
	switch {
	case !walExists && !shmExists:
		b.add(g, harness+" sidecars", CheckWARN, "DB without -wal/-shm: if the DB is in WAL mode and the harness is alive, recent data is not readable (D2); if it is closed, it may be that the checkpoint was already applied")
	case walExists && !shmExists:
		// G2 (v1.5): closed harness with WAL without checkpoint — verified on the
		// host (modernc in mode=ro would open and CREATE the -shm: forbidden).
		b.add(g, harness+" sidecars", CheckWARN, "-wal present WITHOUT -shm (harness closed, G2/D2): a readonly reader cannot open WAL without a wal-index and the -shm is NOT recovered (WRITING to the harness tree is FORBIDDEN) — WAL data is never reported as fresh; source UNKNOWN source_unreadable until the harness (or the system) checkpoints")
	case walOK && shmOK:
		b.add(g, harness+" sidecars", CheckOK, "live readable DB: .db/-wal/-shm accessible (D2/O7: WAL read without blocking the harness)")
	default:
		b.add(g, harness+" sidecars", CheckWARN, "sidecars with partial permissions (D2): the read may degrade to UNKNOWN source_unreadable")
	}
}

func dbFileOfManifest(m *manifest.Manifest) string {
	if v, ok := m.Params["db"].(string); ok {
		return v
	}
	return ""
}

func resolveForOS(m *manifest.Manifest) []string {
	list := m.Paths[runtime.GOOS]
	var out []string
	for _, p := range list {
		if resolved, err := pathsExpand(p); err == nil && strings.TrimSpace(resolved) != "" {
			out = append(out, resolved)
		}
	}
	return out
}

func baseOf(p string) string { return baseNameOf(p) }

func countSubDirs(root string) int {
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------- processes (R12)

func checkProcesses(ctx context.Context, b *checkBuilder, st *store.Store) {
	g := "processes"
	harnesses := []string{"claude-code", "opencode", "hermes", "antigravity", "codex"}
	res, err := watcher.ProbeProcesses(ctx, harnesses)
	if err != nil {
		b.add(g, "sampling", CheckWARN, "process sampling unavailable (A2 corroboration degraded): "+err.Error())
		return
	}
	total := 0
	cwdAny := false
	for _, h := range harnesses {
		hp := res[h]
		total += hp.Procs
		if hp.WithCWD > 0 {
			cwdAny = true
		}
		switch {
		case hp.Procs > 0 && hp.WithCWD > 0:
			b.add(g, h, CheckOK, fmt.Sprintf("%d live harness process(es); session association available (cwd readable)", hp.Procs))
		case hp.Procs > 0:
			// R12: without cwd the session association is NOT emitted; the per-session
			// CRITICAL degrades to harness corroboration — EXPLICIT
			// degradation, never a CRITICAL without a verified link.
			b.add(g, h, CheckWARN, fmt.Sprintf("%d live process(es) but cwd NOT readable: session association unavailable — the per-session CRITICAL degrades to harness corroboration (R12: 'session X died' is lost, 'the harness died' remains)", hp.Procs))
		default:
			b.add(g, h, CheckINFO, "no live processes in this sampling (best-effort corroboration, A2)")
		}
	}
	if total == 0 {
		b.add(g, "summary", CheckINFO, "no harness with live processes: primary liveness rests ONLY on on-disk source activity (ADR-0003)")
	}
	_ = cwdAny
}

// ---------------------------------------------------------------- rlimit (§2.5)

func checkNOFILE(b *checkBuilder) {
	g := "rlimit (§2.5)"
	nf := watcher.NOFILENow()
	if nf.N_A {
		b.add(g, "RLIMIT_NOFILE", CheckINFO, "not applicable on this platform (native recursive RDCW, §2.0/R3)")
		return
	}
	if nf.Err != nil {
		b.add(g, "RLIMIT_NOFILE", CheckWARN, "could not read the limit: "+nf.Err.Error())
		return
	}
	detail := fmt.Sprintf("soft %d / hard %d (kqueue opens one descriptor PER FILE on macOS, R3)", nf.Soft, nf.Hard)
	switch {
	case nf.Hard < 1024:
		b.add(g, "RLIMIT_NOFILE", CheckWARN, detail+" — hard limit LOW: the watcher degrades to the aggressive hot set and doctor reports it; never a silent EMFILE (§2.5)")
	case nf.Soft < 1024:
		b.add(g, "RLIMIT_NOFILE", CheckWARN, detail+" — soft limit low: the daemon raises it at startup (soft→hard); if it cannot, a more aggressive hot set (§2.5)")
	default:
		b.add(g, "RLIMIT_NOFILE", CheckOK, detail)
	}
}

// ---------------------------------------------------------------- buffer

func checkBuffer(b *checkBuilder, ps paths.PathSet, cfg config.Config, st *store.Store, now time.Time, meta map[string]string) {
	g := "buffer"
	if st == nil {
		b.add(g, "health", CheckINFO, "no buffer (run `scout watch` first): no health to report")
		return
	}
	size := bufferSize(ps.Buffer)
	wal, shm := bufferSidecars(ps.Buffer)
	detail := fmt.Sprintf("%s (%d bytes)", ps.Buffer, size)
	switch {
	case wal && shm:
		detail += ", active WAL (§5)"
	case wal:
		detail += ", -wal present without -shm"
	default:
		detail += ", no WAL sidecars (buffer not open for write right now)"
	}
	b.add(g, "health", CheckOK, detail)
	// Identity (Task 7/I6): today only the migration and the tests write
	// identity_version/identity_migrated — nobody READ them. The doctor reports
	// the declared contract; a non-1 value or a pending migration → WARN.
	switch iv := meta["identity_version"]; iv {
	case "":
		b.add(g, "identity (I6)", CheckWARN, "meta.identity_version missing: buffer created before the identity contract v1 (Task 7) — the daemon's next write-mode open writes it")
	case "1":
		if n := meta["identity_migrated"]; n != "" {
			b.add(g, "identity (I6)", CheckOK, "identity contract v1 (migration 1.2/1.3→1.4 applied: "+n+" row(s) merged)")
		} else {
			b.add(g, "identity (I6)", CheckOK, "identity contract v1 (no migration: the buffer was born in the contract)")
		}
	default:
		b.add(g, "identity (I6)", CheckWARN, "meta.identity_version = "+iv+" unrecognized (current '1', I6): update scout — agent_id may follow another composition")
	}
	if cap := int64(cfg.Retention.DiskCapMB) * 1024 * 1024; cap > 0 && size > cap {
		b.add(g, "disk cap (§5)", CheckWARN, fmt.Sprintf("the buffer (%d bytes) exceeds the configured cap (%d MB): compaction is aggressive and doctor reports it (§5)", size, cfg.Retention.DiskCapMB))
	} else {
		b.add(g, "disk cap (§5)", CheckOK, fmt.Sprintf("%d bytes of %d MB configured", size, cfg.Retention.DiskCapMB))
	}
	ctx := context.Background()
	if n, err := st.CountRawSamples(ctx); err != nil {
		b.add(g, "raw samples", CheckWARN, err.Error())
	} else {
		b.add(g, "raw samples", CheckINFO, fmt.Sprintf("%d rows (retention %d days, C5)", n, cfg.Retention.RawDays))
	}
	if ostats, err := st.LoadOutboxStats(ctx); err != nil {
		b.add(g, "sync_outbox", CheckWARN, err.Error())
	} else {
		b.add(g, "sync_outbox", CheckINFO, fmt.Sprintf("%d row(s), %d pending, %d discarded range(s) unconfirmed (§5)", ostats.Total, ostats.Pending, ostats.DiscardedRanges))
	}
	if stats, err := st.LoadCursorStats(ctx); err != nil {
		b.add(g, "cursors", CheckWARN, err.Error())
	} else {
		oldest := "—"
		if stats.StaleSource != "" {
			oldest = truncate(stats.StaleSource, 24) + " (" + humanAgo(stats.OldestAt, now.UnixMilli()) + ")"
		}
		b.add(g, "cursors", CheckINFO, fmt.Sprintf("%d source(s) with cursor; oldest: %s (hashed source-safe, C4)", stats.Total, oldest))
	}
}

// ---------------------------------------------------------------- privacy (§6.2)

func checkPrivacy(ctx context.Context, b *checkBuilder, ps paths.PathSet, cfg config.Config, st *store.Store) {
	g := "privacy (§6.2)"
	embedded, errs, err := manifest.LoadEmbedded()
	if err != nil {
		b.add(g, "allowlist", CheckFAIL, err.Error())
		return
	}
	for f, e := range errs {
		b.add(g, "allowlist "+f, CheckFAIL, e.Error())
	}
	harnesses := make([]string, 0, len(embedded))
	for h := range embedded {
		harnesses = append(harnesses, h)
	}
	sort.Strings(harnesses)
	for _, h := range harnesses {
		m := embedded[h]
		b.add(g, "allowlist "+h, CheckINFO, fmt.Sprintf("allow [%s]; hash (local HMAC, §6.2) [%s]",
			strings.Join(m.Allow, ", "), strings.Join(m.Hash, ", ")))
	}
	if cfg.Privacy.AllowlistExtra != nil {
		b.add(g, "allowlist_extra", CheckINFO, fmt.Sprintf("%v (can ONLY restrict further, §7)", cfg.Privacy.AllowlistExtra))
	}
	if key, err := redactLoad(ps.HashKey); err == nil {
		b.add(g, "fingerprint hash_key_id (§6.2)", CheckINFO, key.Fingerprint()+" (the key NEVER travels: not in buffer, nor logs, nor outbox — R8)")
	} else {
		b.add(g, "fingerprint hash_key_id (§6.2)", CheckINFO, "no local key yet (the daemon's first start generates it)")
	}
	// agent_locations (v1.6, point 3): the ONLY table with the clear-text path,
	// LOCAL-ONLY by design — here the boundary is declared WITHOUT printing
	// any path (the privacy report carries no paths, §6.2).
	policy := strings.ToLower(strings.TrimSpace(cfg.Paths.PathPolicy))
	if policy == "" {
		policy = "hash"
	}
	b.add(g, "agent_locations (v1.6, LOCAL-ONLY)", CheckINFO, fmt.Sprintf(
		"agent location and readable name ONLY in the local buffer: never in samples/attrs/sync_outbox/export by default nor logs; paths.path_policy = %s (governs future export/push, NEVER local status; clear = the export carries clear-text paths)", policy))
	if st == nil {
		b.add(g, "attrs sample", CheckINFO, "no buffer: no sample to audit")
		return
	}
	views, err := st.LoadAgentViews(ctx)
	if err != nil {
		b.add(g, "attrs sample", CheckWARN, err.Error())
		return
	}
	for _, v := range views {
		if v.SampleAttrsJSON == "" {
			continue
		}
		var pretty map[string]any
		if json.Unmarshal([]byte(v.SampleAttrsJSON), &pretty) == nil {
			if raw, err := json.Marshal(pretty); err == nil {
				b.add(g, "attrs sample", CheckINFO, "agent "+truncate(v.AgentID, 40)+": "+truncate(string(raw), 300)+" (metrics-only, ≤ 8 KB, §5)")
				break
			}
		}
	}
}

// ---------------------------------------------------------------- install/uninstall

// renderSteps prints the actionable install/uninstall summary (table
// [STATE] step: detail) + the closing notes. In JSON it encodes the steps.
// The color is NOT decided here with isTTY: it queries the UNIQUE gate
// (colorEnabled, color.go) that the command resolved at startup.
func renderSteps(w *os.File, cmdName string, steps []Check, asJSON, failed bool) {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		// contract_version (step 2): the --json output contract declares its
		// own version, independent of the buffer's schema_version.
		_ = enc.Encode(map[string]any{"contract_version": ContractVersion, "command": cmdName, "steps": steps})
		return
	}
	fmt.Fprintf(w, "\n== %s ==\n", cmdName)
	for _, c := range steps {
		fmt.Fprintf(w, "[%s] %s: %s\n", colorDoctorState(c.State), c.Name, c.Detail)
	}
	fmt.Fprintf(w, "%s: %d step(s)\n", cmdName, len(steps))
	switch {
	case cmdName == "install":
		if !failed {
			fmt.Fprintln(w, "→ Close and reopen the terminal for the new PATH to take effect (if it was modified).")
			fmt.Fprintln(w, "→ Verify with: scout doctor   (and `scout status` after the first cycle)")
		}
	case failed:
		fmt.Fprintln(w, "→ uninstall finished WITH unresolved critical items (see [FAIL] above): review and retry.")
	}
}

// ---------------------------------------------------------------- render

func renderDoctor(w *os.File, checks []Check, opts DoctorOptions) {
	if opts.JSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		// contract_version (step 2): the --json output contract declares its
		// own version, independent of the buffer's schema_version.
		_ = enc.Encode(map[string]any{"contract_version": ContractVersion, "checks": checks})
		return
	}
	group := ""
	for _, c := range checks {
		if c.Group != group {
			group = c.Group
			fmt.Fprintf(w, "\n== %s ==\n", group)
		}
		fmt.Fprintf(w, "[%s] %s: %s\n", colorDoctorState(c.State), c.Name, c.Detail)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "doctor: %d check(s)\n", len(checks))
}

func colorDoctorState(s CheckState) string {
	if !colorEnabled() {
		return string(s)
	}
	switch s {
	case CheckOK:
		return ansiGreen + string(s) + ansiReset
	case CheckWARN:
		return ansiYellow + string(s) + ansiReset
	case CheckFAIL:
		return ansiRed + string(s) + ansiReset
	default:
		return ansiGray + string(s) + ansiReset
	}
}
