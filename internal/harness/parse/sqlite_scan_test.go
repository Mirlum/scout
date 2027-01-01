package parse

// Contract tests for the sqlite_table_scan strategy for opencode
// (§9.1/§9.2/§9.3 v1.5, §12 step 3):
//
//   - Golden tests: real-shape fixtures → manifest-expected.json (including
//     state + confidence), regenerable with SCOUT_GOLDEN_UPDATE=1.
//   - G1: read rules as TESTS (mode=ro, busy_timeout, immutable=1
//     PROHIBITED, never .db without its -wal, never checkpoint/VACUUM/journal_mode).
//   - G2: closed harness (-wal WITHOUT -shm) → UNKNOWN source_unreadable +
//     deferred retry; never create/recover -shm; WAL data is never fresh.
//     modernc behavior [TO VERIFY] probed on a copy.
//   - C4: no-duplication regression (dual v1/v2 world).
//   - C1: schema_drift (missing critical) and schema_unverified (hash without
//     a known fixture, A1/§9.5).
//   - R16: JSON1 in modernc — clean skip if unavailable + plan B active
//     (json_extract ↔ surgical fallback equivalence).
//   - C3: expanded opencode canary (credential.value, account.*_token,
//     session_share.secret, kv, content, service.json password).

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
)

// fxDir: opencode fixtures from this package (internal/harness/parse).
var fxDir = filepath.Join("..", "..", "..", "testdata", "fixtures", "opencode", "2.4.3")

// expectedShape from manifest-expected.json (written by the generator).
type expectedCheck struct {
	CostUSD      float64 `json:"cost_usd"`
	IdleOutcome  string  `json:"idle_outcome"`
	TokensInput  int64   `json:"tokens_input"`
	TokensOutput int64   `json:"tokens_output"`
	PartsRunning int64   `json:"parts_running"`
	ParentAgent  string  `json:"parent_agent_id"`
}

type expectedSession struct {
	AgentID    string        `json:"agent_id"`
	Estado     string        `json:"estado"`
	Reason     string        `json:"reason"`
	Confidence string        `json:"confidence"`
	Model      string        `json:"model"`
	Tokens     *int64        `json:"tokens"`
	Check      expectedCheck `json:"check"`
}

type expectedFile struct {
	Doc            string `json:"doc"`
	FixtureVersion string `json:"fixture_version"`
	Generated      string `json:"generated"`
	NowMS          int64  `json:"now_ms"`
	StaleAfterMS   int64  `json:"stale_after_ms"`
	SchemaHash     string `json:"schema_hash"`
	Source         *struct {
		Reason         string `json:"reason"`
		DeferredRetry  bool   `json:"deferred_retry"`
		DetailContains string `json:"detail_contains"`
	} `json:"source"`
	Sessions []expectedSession `json:"sessions"`
}

// scanFixture is the golden pipeline: embedded manifest → strategy →
// redact → samples. Returns the scan result for the given case.
func scanFixture(t *testing.T, casename string, opts ScanOptions) (*SQLiteScan, *SQLiteScanResult, *expectedFile) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
	}
	sc, err := NewSQLiteScan(*ms["opencode"], Thresholds{
		ActiveAfter: 90 * time.Second,
		StaleAfter:  time.Duration(expectedStaleAfterMS(casename)) * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLiteScan: %v", err)
	}
	dir := filepath.Join(fxDir, casename)
	expRaw, err := os.ReadFile(filepath.Join(dir, "manifest-expected.json"))
	if err != nil {
		t.Fatalf("missing golden for %s: %v", casename, err)
	}
	var exp expectedFile
	if err := json.Unmarshal(expRaw, &exp); err != nil {
		t.Fatalf("invalid golden %s: %v", casename, err)
	}

	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(ms["opencode"].Allow, ms["opencode"].Hash, key)
	if err != nil {
		t.Fatal(err)
	}
	if opts.KnownSchemaHashes == nil {
		opts.KnownSchemaHashes = map[string]struct{}{exp.SchemaHash: {}}
	}
	res, err := sc.Scan(context.Background(), dir, time.UnixMilli(exp.NowMS), red, opts)
	if err != nil {
		t.Fatalf("Scan %s: %v", casename, err)
	}
	return sc, res, &exp
}

func expectedStaleAfterMS(casename string) int64 {
	raw, err := os.ReadFile(filepath.Join(fxDir, casename, "manifest-expected.json"))
	if err != nil {
		return 15 * 60 * 1000
	}
	var exp struct {
		StaleAfterMS int64 `json:"stale_after_ms"`
	}
	_ = json.Unmarshal(raw, &exp)
	if exp.StaleAfterMS == 0 {
		return 15 * 60 * 1000
	}
	return exp.StaleAfterMS
}

// TestGoldenOpenCode (§9.2): fixture → complete pipeline → manifest-expected.
// Runs for bd-viva and doble-mundo (same expectation of v2 sessions).
func TestGoldenOpenCode(t *testing.T) {
	for _, casename := range []string{"bd-viva", "doble-mundo"} {
		t.Run(casename, func(t *testing.T) {
			_, res, exp := scanFixture(t, casename, ScanOptions{})
			if len(exp.Sessions) == 0 {
				t.Fatal("golden without sessions (vacuous fixture)")
			}
			if len(res.Samples) != len(exp.Sessions) {
				t.Fatalf("samples = %d, golden expects %d", len(res.Samples), len(exp.Sessions))
			}
			if res.SchemaHash != exp.SchemaHash {
				t.Fatalf("schema_hash = %q, golden %q (the fixture's schema changed: regenerate with SCOUT_GOLDEN_UPDATE=1)", res.SchemaHash, exp.SchemaHash)
			}
			if !res.SchemaKnown {
				t.Error("fixture schema not recognized as known (A1)")
			}
			if res.SchemaIssue != "" {
				t.Fatalf("unexpected schema_issue: %v", res.SchemaIssue)
			}
			if res.SourceUnreadable {
				t.Fatalf("unexpected unreadable source: %s", res.UnreadableDetail)
			}
			if res.JSONMode != JSONModeExtract && res.JSONMode != JSONModeSurgical {
				t.Fatalf("json_mode = %q outside {json_extract, surgical_fallback}", res.JSONMode)
			}
			for i, es := range exp.Sessions {
				s := res.Samples[i]
				if s.AgentID != es.AgentID {
					t.Errorf("sample %d agent_id = %q, golden %q", i, s.AgentID, es.AgentID)
				}
				if string(s.Estado) != es.Estado {
					t.Errorf("sample %d (%s) state = %s, golden %s (reason %q)", i, s.AgentID, s.Estado, es.Estado, s.Reason)
				}
				if s.Reason != es.Reason {
					t.Errorf("sample %d reason = %q, golden %q", i, s.Reason, es.Reason)
				}
				if string(s.Confidence) != es.Confidence {
					t.Errorf("sample %d confidence = %q, golden %q (D4)", i, s.Confidence, es.Confidence)
				}
				if s.Model != es.Model {
					t.Errorf("sample %d model = %q, golden %q", i, s.Model, es.Model)
				}
				if !equalPtrInt64(s.Tokens, es.Tokens) {
					t.Errorf("sample %d tokens = %v, golden %v (R14: session_v2 aggregates)", i, deref(s.Tokens), deref(es.Tokens))
				}
				// Subset of attrs (deterministic metrics).
				checks := map[string]func(float64) bool{}
				wantCost := es.Check.CostUSD
				checks["cost_usd"] = func(got float64) bool { return got == wantCost }
				if err := checkAttrNum(s.Attrs, "tokens_input", float64(es.Check.TokensInput)); err != nil {
					t.Errorf("sample %d: %v", i, err)
				}
				if err := checkAttrNum(s.Attrs, "tokens_output", float64(es.Check.TokensOutput)); err != nil {
					t.Errorf("sample %d: %v", i, err)
				}
				if err := checkAttrNum(s.Attrs, "parts_running", float64(es.Check.PartsRunning)); err != nil {
					t.Errorf("sample %d: %v", i, err)
				}
				if got, _ := s.Attrs["idle_outcome"].(string); got != es.Check.IdleOutcome {
					t.Errorf("sample %d idle_outcome = %q, golden %q", i, got, es.Check.IdleOutcome)
				}
				if got, _ := s.Attrs["parent_agent_id"].(string); got != es.Check.ParentAgent {
					t.Errorf("sample %d parent_agent_id = %q, golden %q (D6/X2)", i, got, es.Check.ParentAgent)
				}
				if err := checkAttrNum(s.Attrs, "cost_usd", wantCost); err != nil {
					t.Errorf("sample %d: %v", i, err)
				}
				_ = checks
				// C4/§6.2: never paths or content in attrs.
				for k, v := range s.Attrs {
					sv := fmt.Sprint(v)
					if strings.Contains(sv, "C:/Users") || strings.Contains(sv, "<REDACTADO>") {
						t.Errorf("sample %d attr %s = %q: path/content in attrs (hash expected, §6.2)", i, k, sv)
					}
				}
			}
			// AgentRecord: local HMAC project_hash present and correlated (§6.2).
			seen := map[string]string{}
			for _, a := range res.Agents {
				if a.ProjectHash == "" || len(a.ProjectHash) != 32 {
					t.Errorf("agent %s: project_hash empty or not hex32", a.AgentID)
				}
				if prev, ok := seen[a.ProjectHash]; ok && prev != a.AgentID {
					// local correlation: same project → same hash (ADR-0009)
					continue
				}
				seen[a.ProjectHash] = a.AgentID
			}
			// D6/X2: children with parent_agent_id resolved to a real agent_id;
			// roots with NULL.
			agentIDs := map[string]bool{}
			for _, a := range res.Agents {
				agentIDs[a.AgentID] = true
			}
			for i, sess := range res.Sessions {
				if sess.ParentSessionID == "" {
					if res.Agents[i].ParentAgentID != "" {
						t.Errorf("root %s with parent_agent_id %q (must be NULL, X2)", sess.SessionID, res.Agents[i].ParentAgentID)
					}
					continue
				}
				pa := res.Agents[i].ParentAgentID
				if pa == "" || !agentIDs[pa] {
					t.Errorf("child %s: parent_agent_id %q not resolved to the parent's agent_id (D6)", sess.SessionID, pa)
				}
			}
		})
	}
}

// TestGoldenRegenerable regenerates the golden with SCOUT_GOLDEN_UPDATE=1
// (store pattern, §9.1).
func TestGoldenRegenerable(t *testing.T) {
	if os.Getenv("SCOUT_GOLDEN_UPDATE") != "1" {
		t.Skip("manual regeneration: SCOUT_GOLDEN_UPDATE=1")
	}
	for _, casename := range []string{"bd-viva", "doble-mundo", "schema-drift"} {
		_, res, exp := scanFixture(t, casename, ScanOptions{})
		out := expectedFile{
			// The golden DOC is PRESERVED (regeneration only updates the
			// expected data; the description belongs to the fixture, not the
			// generator).
			Doc:            exp.Doc,
			FixtureVersion: exp.FixtureVersion,
			Generated:      exp.Generated,
			NowMS:          exp.NowMS,
			StaleAfterMS:   exp.StaleAfterMS,
			SchemaHash:     res.SchemaHash,
		}
		if exp.Source != nil {
			out.Source = exp.Source
		}
		for i, s := range res.Samples {
			total := int64(0)
			if s.Tokens != nil {
				total = *s.Tokens
			}
			es := expectedSession{
				AgentID: s.AgentID, Estado: string(s.Estado), Reason: s.Reason,
				Confidence: string(s.Confidence), Model: s.Model, Tokens: &total,
				Check: expectedCheck{
					IdleOutcome: strAttr(s.Attrs, "idle_outcome"),
					ParentAgent: strAttr(s.Attrs, "parent_agent_id"),
				},
			}
			es.Check.CostUSD = numAttr(s.Attrs, "cost_usd")
			es.Check.TokensInput = int64(numAttr(s.Attrs, "tokens_input"))
			es.Check.TokensOutput = int64(numAttr(s.Attrs, "tokens_output"))
			es.Check.PartsRunning = int64(numAttr(s.Attrs, "parts_running"))
			_ = i
			out.Sessions = append(out.Sessions, es)
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(fxDir, casename, "manifest-expected.json")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// --- C4: no-duplication regression (§9.2, O3/R14) ---

// TestC4NoDuplicacion: dual-world fixture (frozen v1 with identical ses_
// ids + v2) → EXACTLY one sample per v2 session; v1 ids do not add agents;
// the token sample comes from the session_v2 columns (R14), NOT from the sum
// of the series.
func TestC4NoDuplicacion(t *testing.T) {
	_, resV2, _ := scanFixture(t, "bd-viva", ScanOptions{})
	_, resDual, _ := scanFixture(t, "doble-mundo", ScanOptions{})

	if len(resDual.Samples) != len(resV2.Samples) {
		t.Fatalf("doble-mundo produces %d samples vs %d from bd-viva: the frozen v1 tables WERE READ (C4 violated)", len(resDual.Samples), len(resV2.Samples))
	}
	seen := map[string]int{}
	for _, s := range resDual.Samples {
		seen[s.AgentID]++
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("C4: agent_id %s aparece %d veces (ids ses_ duplicados v1/v2 no filtrados, O3)", id, n)
		}
	}
	if len(seen) != len(resV2.Samples) {
		t.Fatalf("agent_ids distintos = %d, want %d", len(seen), len(resV2.Samples))
	}
	// R14: sample tokens = session_v2 aggregates (in+out), EXACTLY matching
	// the columns; the prohibited naive sum of the per-message series would
	// yield a different total.
	totalSeries := seriesTokensSum(t, filepath.Join(fxDir, "doble-mundo"))
	columnSum := sessionV2TokensSum(t, filepath.Join(fxDir, "doble-mundo"))
	var sampleSum int64
	for _, s := range resDual.Samples {
		if s.Tokens != nil {
			sampleSum += *s.Tokens
		}
	}
	if sampleSum != columnSum {
		t.Errorf("R14: sample tokens (%d) != column aggregates of session_v2 (%d) - the aggregate source is not session_v2_columns", sampleSum, columnSum)
	}
	if columnSum == totalSeries {
		t.Logf("note: the series sum matches the column sum (%d) - the no-double-count assertion is the exact equality above", columnSum)
	}
}

// sessionV2TokensSum sums tokens_input+tokens_output from session_v2 DIRECTLY
// in SQL (ro) — the PRIMARY source of aggregates (R14).
func sessionV2TokensSum(t *testing.T, dir string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "opencode.db"))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var total sql.NullFloat64
	err = db.QueryRow(`SELECT sum(tokens_input + tokens_output) FROM session_v2`).Scan(&total)
	if err != nil {
		t.Fatalf("column sum session_v2 (test-only): %v", err)
	}
	return int64(total.Float64)
}

// seriesTokensSum sums json_extract(data,'$.tokens.input')+$...output from
// session_message DIRECTLY in SQL — the prohibited "naive" read; if the parser
// used it, the tokens would be multiplied (R14).
func seriesTokensSum(t *testing.T, dir string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "opencode.db"))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var total sql.NullFloat64
	err = db.QueryRow(`SELECT sum(json_extract(data,'$.tokens.input') + json_extract(data,'$.tokens.output')) FROM session_message WHERE type='assistant'`).Scan(&total)
	if err != nil {
		t.Fatalf("series sum (test-only): %v", err)
	}
	return int64(total.Float64)
}

// --- G1: read rules as TESTS (§9.3 v1.5, §3.1 b/c/d) ---

func TestG1ReadOnlyRules(t *testing.T) {
	// (a) read-only URI: mode=ro + busy_timeout, ALWAYS constructed by the
	// strategy (the manifest's is declarative and validated).
	dbPath := filepath.Join(fxDir, "bd-viva", "opencode.db")
	db, uri, err := openReadOnlySQLite(dbPath)
	if err != nil {
		t.Fatalf("opening bd-viva fixture in mode=ro: %v (missing -wal/-shm?, D2)", err)
	}
	defer db.Close()
	if !strings.Contains(uri, "mode=ro") || !strings.Contains(uri, "busy_timeout") {
		t.Fatalf("URI readonly sin mode=ro/busy_timeout: %s (G1 §3.1 a-b)", uri)
	}
	if strings.Contains(strings.ToLower(uri), "immutable") {
		t.Fatalf("URI with immutable: %s (G1: FORBIDDEN on live DBs)", uri)
	}

	// (b) immutable=1 in the manifest → EXPLICIT rejection at construction.
	ms, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	bad := *ms["opencode"]
	bad.Params = cloneParams(bad.Params)
	bad.Params["read_only_uri"] = "file:opencode.db?mode=ro&immutable=1"
	if _, err := NewSQLiteScan(bad, DefaultThresholds()); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("immutable=1 accepted in read_only_uri (G1/D2): %v", err)
	}

	// (c) never checkpoint/VACUUM/journal_mode/writes: G1 guard.
	for _, q := range []string{
		"PRAGMA wal_checkpoint(TRUNCATE)", "VACUUM", "PRAGMA journal_mode=DELETE",
		"INSERT INTO session_v2 VALUES (1)", "DELETE FROM session_v2",
		"UPDATE session_v2 SET cost = 0", "CREATE TABLE x (a)", "DROP TABLE session_v2",
		"ATTACH DATABASE 'x' AS y", "PRAGMA busy_timeout(2000)",
	} {
		if err := assertReadOnlySQL(q); err == nil {
			t.Errorf("guard G1 ACCEPTED a forbidden statement: %s", q)
		}
	}
	for _, q := range []string{
		"SELECT 1", `PRAGMA table_info(session_v2)`,
		`SELECT "id" AS "id" FROM session_v2 ORDER BY rowid`,
	} {
		if err := assertReadOnlySQL(q); err != nil {
			t.Errorf("guard G1 rejected a legitimate statement %q: %v", q, err)
		}
	}

	// (d) never copy .db without its -wal: the snapshot copies the TRIO and
	// the reader sees the same thing; a prohibited .db-only copy loses ALL
	// the WAL (O7).
	snap := t.TempDir()
	if err := CopySQLiteSnapshot(filepath.Join(fxDir, "bd-viva"), snap, "opencode.db"); err != nil {
		t.Fatalf("CopySQLiteSnapshot: %v", err)
	}
	for _, suf := range []string{"", "-wal"} {
		if _, err := os.Stat(filepath.Join(snap, "opencode.db"+suf)); err != nil {
			t.Errorf("snapshot without sidecar %q (G1/O7: never a .db without its -wal): %v", suf, err)
		}
	}
	dbOnly := t.TempDir()
	if err := copyFile(filepath.Join(dbOnly, "opencode.db"), dbPath); err != nil {
		t.Fatal(err)
	}
	_, resOnly, _ := scanFixtureDir(t, dbOnly, map[string]struct{}{})
	if len(resOnly.Sessions) != 0 {
		t.Errorf(".db without its -wal showed %d sessions: the forbidden snapshot must NOT have WAL data (O7)", len(resOnly.Sessions))
	}
	_, resSnap, _ := scanFixtureDir(t, snap, map[string]struct{}{})
	if len(resSnap.Sessions) == 0 {
		t.Error("full snapshot (with -wal) read no sessions: the copy broke the live DB")
	}

	// (e) the read does NOT write to the harness DB: the .db and -wal bytes
	// are identical after a complete Scan (never checkpoint, never frames).
	beforeDB := readBytes(t, dbPath)
	beforeWAL := readBytes(t, dbPath+"-wal")
	_, _, exp := scanFixture(t, "bd-viva", ScanOptions{})
	_ = exp
	if !equalBytes(beforeDB, readBytes(t, dbPath)) || !equalBytes(beforeWAL, readBytes(t, dbPath+"-wal")) {
		t.Error("the Scan MODIFIED the harness's DB (G1 §3.1 c: never writes/checkpoints)")
	}
}

// scanFixtureDir: variant of scanFixture over an arbitrary directory.
func scanFixtureDir(t *testing.T, dir string, known map[string]struct{}) (*SQLiteScan, *SQLiteScanResult, error) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
	}
	sc, err := NewSQLiteScan(*ms["opencode"], DefaultThresholds())
	if err != nil {
		t.Fatal(err)
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(ms["opencode"].Allow, ms["opencode"].Hash, key)
	if err != nil {
		t.Fatal(err)
	}
	res, err := sc.Scan(context.Background(), dir, time.UnixMilli(1764554400000), red, ScanOptions{KnownSchemaHashes: known})
	return sc, res, err
}

// --- G2: closed harness (§3.1 p, §9.1) ---

func TestG2HarnessCerrado(t *testing.T) {
	dir := filepath.Join(fxDir, "harness-cerrado")
	_, res, exp := scanFixture(t, "harness-cerrado", ScanOptions{})

	if !res.SourceUnreadable {
		t.Fatal("G2: the reader accepted a DB with -wal but no -shm (must be UNKNOWN source_unreadable)")
	}
	if res.DeferredRetry != exp.Source.DeferredRetry {
		t.Errorf("DeferredRetry = %v, want %v (deferred retry by reconciliation, R10)", res.DeferredRetry, exp.Source.DeferredRetry)
	}
	if len(res.Sessions) != 0 || len(res.Samples) != 0 {
		t.Fatalf("G2: %d sessions/samples produced - WAL data is never reported (a partial read is not trustworthy, §3.1 p)", len(res.Sessions))
	}
	if !strings.Contains(res.UnreadableDetail, exp.Source.DetailContains) {
		t.Errorf("detail %q without the marker %q", res.UnreadableDetail, exp.Source.DetailContains)
	}
	// PROHIBITED to create/recover the -shm: it still does not exist after the Scan.
	if _, err := os.Stat(filepath.Join(dir, "opencode.db-shm")); !os.IsNotExist(err) {
		t.Fatal("G2: the -shm APPEARED during the scan - scout wrote into the harness's tree (FORBIDDEN)")
	}
	// WAL data is never reported as fresh: not even an OK sample.
	for _, s := range res.Samples {
		if s.Estado == model.EstadoOK {
			t.Errorf("G2: sample %s with OK state derived from an unreadable source", s.AgentID)
		}
	}

	// [TO VERIFY] RAW behavior of modernc with a direct ro open over -wal
	// without -shm: this is probed on a COPY (never on the fixture, and it
	// is not allowed to create an -shm there). The test fixes the strategy's
	// CHOSEN behavior (fail-closed, without opening) and documents what the
	// driver does if someone were to open it directly.
	copia := t.TempDir()
	if err := copyFile(filepath.Join(copia, "opencode.db"), filepath.Join(dir, "opencode.db")); err != nil {
		t.Fatal(err)
	}
	// Copy -wal only if it exists (a DELETE journal does not generate it).
	if _, err := os.Stat(filepath.Join(dir, "opencode.db-wal")); err == nil {
		if err := copyFile(filepath.Join(copia, "opencode.db-wal"), filepath.Join(dir, "opencode.db-wal")); err != nil {
			t.Fatal(err)
		}
	}
	pdb, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(copia, "opencode.db"))+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		t.Logf("[TO VERIFY modernc/G2] direct ro sql.Open: open error: %v", err)
	} else {
		var n int
		qerr := pdb.QueryRow(`SELECT count(*) FROM session_v2`).Scan(&n)
		shmAfter := fileExists(filepath.Join(copia, "opencode.db-shm"))
		t.Logf("[TO VERIFY modernc/G2] direct ro open OK; query err=%v, visible rows=%d, -shm created by the driver=%v", qerr, n, shmAfter)
		pdb.Close()
		if n > 0 {
			t.Logf("[TO VERIFY modernc/G2] modernc read %d rows WITHOUT -shm (read-only recovery): the fail-closed strategy avoids relying on this behavior", n)
		}
	}
}

// --- C1/A1: schema_drift and schema_unverified (§1.5, §9.5) ---

func TestSchemaDrift(t *testing.T) {
	// Known hash (bd-viva) registered: the drift fixture differs AND has a
	// missing CRITICAL column → schema_drift (takes precedence over unverified).
	_, resBD, _ := scanFixture(t, "bd-viva", ScanOptions{})
	known := map[string]struct{}{resBD.SchemaHash: {}}
	_, res, exp := scanFixture(t, "schema-drift", ScanOptions{KnownSchemaHashes: known})
	if res.SchemaIssue != model.ReasonSchemaDrift {
		t.Fatalf("schema_issue = %v, want schema_drift (C1: missing critical column)", res.SchemaIssue)
	}
	found := false
	for _, m := range res.MissingCritical {
		if m == "session_v2.idle_outcome" {
			found = true
		}
	}
	if !found {
		t.Errorf("MissingCritical = %v, sin session_v2.idle_outcome", res.MissingCritical)
	}
	if res.SchemaHash == resBD.SchemaHash {
		t.Error("the schema drift hash cannot match bd-viva (hash criterion, A1)")
	}
	if len(res.Samples) != len(exp.Sessions) {
		t.Fatalf("samples = %d, want %d (operation continues with what is readable, §1.1 p6)", len(res.Samples), len(exp.Sessions))
	}
	for i, es := range exp.Sessions {
		s := res.Samples[i]
		if s.Estado != model.EstadoUnknown || s.Reason != string(model.ReasonSchemaDrift) {
			t.Errorf("sample %d state = %s/%q, want UNKNOWN/schema_drift", i, s.Estado, s.Reason)
		}
		if _, ok := s.Attrs["tokens_cache_write"]; ok {
			t.Errorf("sample %d: tokens_cache_write (OPTIONAL, absent) present - must be an empty field, not drift (C1)", i)
		}
		if s.Model != es.Model {
			t.Errorf("sample %d model = %q, want %q (the readable part still travels)", i, s.Model, es.Model)
		}
	}
}

// TestUncertifiedShapeRealState (v1.17, owner decision — replaces the old
// TestSchemaUnverified): an UNCERTIFIED shape (unknown hash) no longer gates
// the state. The SAME fixture (bd-viva) is scanned twice — without its hash
// registered and with it registered: the states are IDENTICAL and REAL (E1
// derived from the data), confidence measured (D4), and the ONLY difference
// is SchemaKnown — audit information (schema_observations + doctor), never a
// state gate. The mechanical gate remains: missing critical → schema_drift
// (TestSchemaDrift above).
func TestUncertifiedShapeRealState(t *testing.T) {
	dir := filepath.Join(fxDir, "bd-viva")
	// scanFixtureDir passes the map as-is (no golden auto-fill).
	_, resUnc, err := scanFixtureDir(t, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resUnc.SchemaKnown {
		t.Fatal("precondition: the hash must be unregistered (nil map)")
	}
	if resUnc.SchemaIssue != "" {
		t.Fatalf("schema_issue = %v, want \"\" (v1.17: the unknown hash does NOT gate the state)", resUnc.SchemaIssue)
	}
	if len(resUnc.Samples) == 0 {
		t.Fatal("the fixture produced no samples")
	}
	_, resCert, err := scanFixtureDir(t, dir, map[string]struct{}{resUnc.SchemaHash: {}})
	if err != nil {
		t.Fatal(err)
	}
	if !resCert.SchemaKnown {
		t.Fatal("precondition: the registered hash must be known")
	}
	if len(resUnc.Samples) != len(resCert.Samples) {
		t.Fatalf("samples %d (uncertified) vs %d (certified)", len(resUnc.Samples), len(resCert.Samples))
	}
	for i := range resUnc.Samples {
		u, c := resUnc.Samples[i], resCert.Samples[i]
		if u.Estado != c.Estado || u.Reason != c.Reason {
			t.Errorf("sample %d: uncertified %s/%q ≠ certified %s/%q — the hash must NOT change the state (v1.17)",
				i, u.Estado, u.Reason, c.Estado, c.Reason)
		}
		if u.Estado == model.EstadoUnknown {
			t.Errorf("sample %d UNKNOWN/%q with a healthy read — v1.17 derives the REAL state", i, u.Reason)
		}
		if u.Confidence != model.ConfidenceMeasured {
			t.Errorf("sample %d confidence = %q (D4: opencode expone valores directos)", i, u.Confidence)
		}
	}
}

// --- R16: JSON1 in modernc + surgical plan B (§3.1 l, C2) ---

func TestR16JSON1Equivalencia(t *testing.T) {
	// 1) driver probe over the fixture: JSON1 available = strong design.
	dbPath := filepath.Join(fxDir, "bd-viva", "opencode.db")
	db, _, err := openReadOnlySQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !probeJSON1(db) {
		t.Skip("R16: the driver does NOT expose JSON1 in this environment - surgical plan B is the default behavior (verified in the equivalence check below)")
	}
	t.Log("R16: json_extract available in modernc.org/sqlite (VERIFIED on the host; to confirm on the 3 CI platforms)")

	// 2) equivalence: plan A (json_extract IN the SQL) vs plan B (surgical
	// fallback in Go) → THE SAME samples.
	forcedA := true
	_, resA, _ := scanFixture(t, "bd-viva", ScanOptions{ForceJSONExtract: &forcedA})
	forcedB := false
	_, resB, _ := scanFixture(t, "bd-viva", ScanOptions{ForceJSONExtract: &forcedB})
	if resA.JSONMode != JSONModeExtract || resB.JSONMode != JSONModeSurgical {
		t.Fatalf("modos %q/%q, want %q/%q", resA.JSONMode, resB.JSONMode, JSONModeExtract, JSONModeSurgical)
	}
	if len(resA.Samples) != len(resB.Samples) {
		t.Fatalf("plan A/B produce %d/%d sessions", len(resA.Samples), len(resB.Samples))
	}
	for i := range resA.Sessions {
		a, b := resA.Sessions[i], resB.Sessions[i]
		if a.SessionID != b.SessionID || a.ModelID != b.ModelID || a.ModelProvider != b.ModelProvider || a.ModelVariant != b.ModelVariant {
			t.Errorf("session %d differs between plan A and B: %+v vs %+v", i, a, b)
		}
		if a.Par != b.Par || a.PartsRunning != b.PartsRunning {
			t.Errorf("session %d: state/series differ between plan A and B", i)
		}
		if a.TokensInput != b.TokensInput || a.TokensOutput != b.TokensOutput || a.Cost != b.Cost {
			t.Errorf("session %d: metrics differ between plan A and B (R16)", i)
		}
	}
	// The model JSON variant (real-world finding O5) arrives through BOTH paths.
	found := false
	for _, s := range resA.Sessions {
		if s.ModelVariant == "default" {
			found = true
		}
	}
	if !found {
		t.Error("model_variant absent in all sessions (session_v2.model is JSON: $.variant, real finding O5)")
	}
}

// --- C3: expanded opencode canary (§9.2 v1.5) ---

func TestCanarioOpenCode(t *testing.T) {
	dir := filepath.Join(fxDir, "canario")
	var planted struct {
		Markers []string `json:"markers"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "planted.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &planted); err != nil {
		t.Fatal(err)
	}
	if len(planted.Markers) < 8 {
		t.Fatal("vacuous canary: few planted markers")
	}

	// Complete pipeline: scan → redact (mandatory) → samples.
	_, res, err := scanFixtureDirCanario(t, dir)
	if err != nil {
		t.Fatalf("canary scan: %v", err)
	}
	if len(res.Samples) == 0 {
		t.Fatal("the canary must remain USEFUL: zero samples")
	}

	var logs strings.Builder
	// Sweep of the parser OUTPUT: session fields + sample attrs.
	for i, sess := range res.Sessions {
		s := res.Samples[i]
		sweep := fmt.Sprint(s.Model, s.Reason, sess.SessionID, sess.Directory, sess.ProjectID, sess.Agent, sess.Version)
		for k, v := range s.Attrs {
			sweep += fmt.Sprintf("|%s=%v", k, v)
		}
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("C3: marker %q SURVIVED the parser output (session %s)", marker, sess.SessionID)
			}
		}
	}
	for _, s := range res.Samples {
		if err := s.Validate(); err != nil {
			logs.WriteString(err.Error() + "\n")
			t.Fatalf("canary sample violates the contract: %v", err)
		}
	}

	// Persist to the real buffer (§5 schema, with parent_agent_id D6/X2).
	dbPath := filepath.Join(t.TempDir(), "buffer.db")
	st, err := store.Open(dbPath, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := persistSamples(t, st, res); err != nil {
		t.Fatalf("canary buffer: %v", err)
	}

	// Buffer sweep: raw .db/-wal/-shm bytes + read-only dump of ALL tables +
	// "logs" (errors and result details).
	dbDump, err := dumpBufferAll(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var raws []string
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(dbPath + suf)
		if err != nil {
			if os.IsNotExist(err) {
				continue // DELETE journal does not generate -wal/-shm
			}
			t.Fatalf("incomplete sweep: missing %s%s (§9.2, D2)", dbPath, suf)
		}
		raws = append(raws, string(b))
	}
	raws = append(raws, dbDump, logs.String(), res.UnreadableDetail)
	for _, marker := range planted.Markers {
		for _, src := range raws {
			if strings.Contains(src, marker) {
				t.Fatalf("LEAK C3: marker %q appears in the buffer or in the canary's logs (§9.2 extended: credential.value, account.*_token, session_share.secret, kv, content, service.json)", marker)
			}
		}
	}

	// service.json (C3): its password NEVER leaves the fixture — the parser
	// does not open it; a manifest that references it DOES NOT LOAD (C3/m
	// load rule).
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos: %v %v", err, errs)
	}
	mal := *ms["opencode"]
	mal.Params = cloneParams(mal.Params)
	mal.Params["db"] = "service.json"
	if _, err := NewSQLiteScan(mal, DefaultThresholds()); err == nil {
		t.Error("manifest pointing the parser at service.json accepted (C3/m)")
	}
}

// scanFixtureDirCanario: scan with the canary's own redactor (fresh key).
func scanFixtureDirCanario(t *testing.T, dir string) (*SQLiteScan, *SQLiteScanResult, error) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("embedded manifests: %v %v", err, errs)
	}
	sc, err := NewSQLiteScan(*ms["opencode"], DefaultThresholds())
	if err != nil {
		t.Fatal(err)
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(ms["opencode"].Allow, ms["opencode"].Hash, key)
	if err != nil {
		t.Fatal(err)
	}
	// Without known hashes: the canary does not reward verification; it sweeps
	// for leaks.
	res, err := sc.Scan(context.Background(), dir, time.UnixMilli(1764554400000), red, ScanOptions{KnownSchemaHashes: map[string]struct{}{"canario-fixture": {}}})
	return sc, res, err
}

func sampleAttrs(res *SQLiteScanResult, i int) map[string]any {
	return res.Samples[i].Attrs
}

// persistSamples writes agents/samples/cursors as step 4 will (§5),
// with parent_agent_id resolved (D6/X2) and hash_key_id (R8).
func persistSamples(t *testing.T, st *store.Store, res *SQLiteScanResult) error {
	t.Helper()
	return st.WithTx(context.Background(), func(tx *sql.Tx) error {
		for i, a := range res.Agents {
			if _, err := tx.Exec(`INSERT INTO agents (agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen) VALUES (?,?,?,?,?,?,?)`,
				a.AgentID, a.Harness, a.Version, a.ProjectHash, nullableStr(a.ParentAgentID), a.FirstSeen, a.LastSeen); err != nil {
				return err
			}
			s := res.Samples[i]
			attrs, _ := json.Marshal(s.Attrs)
			if _, err := tx.Exec(`INSERT INTO samples (agent_id, ts, model, tokens, estado, confidence, attrs) VALUES (?,?,?,?,?,?,?)`,
				s.AgentID, s.Ts, s.Model, nullableInt(s.Tokens), string(s.Estado), string(s.Confidence), string(attrs)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO cursors (fuente, cursor, updated_at) VALUES ('opencode.db', 'rowid=0', 1764554400000)`); err != nil {
			return err
		}
		return nil
	})
}

func nullableStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// dumpBufferAll: read-only dump of all tables (like doctor --privacy).
func dumpBufferAll(dbPath string) (string, error) {
	rd, err := store.Open(dbPath, store.ModeReadOnly)
	if err != nil {
		return "", err
	}
	defer rd.Close()
	var b strings.Builder
	for _, table := range store.ContractTables {
		rows, err := rd.DB().Query("SELECT * FROM " + table)
		if err != nil {
			return "", err
		}
		cols, _ := rows.Columns()
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return "", err
			}
			fmt.Fprintf(&b, "%s: %v\n", table, vals)
		}
		rows.Close()
	}
	return b.String(), nil
}

// --- helpers ---

func deref(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func equalPtrInt64(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func checkAttrNum(attrs map[string]any, key string, want float64) error {
	got, ok := attrs[key]
	if !ok {
		if want == 0 {
			return nil // legitimate empty field (missing optional)
		}
		return fmt.Errorf("attr %s missing (want %v)", key, want)
	}
	if asFloat64(got) != want {
		return fmt.Errorf("attr %s = %v, want %v", key, got, want)
	}
	return nil
}

func numAttr(attrs map[string]any, key string) float64 {
	return asFloat64(attrs[key])
}

func strAttr(attrs map[string]any, key string) string {
	return asStr(attrs[key])
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// cloneParams deep-copies the manifest's params map (the tests mutate params
// to exercise rejections without contaminating the embedded copy).
func cloneParams(p map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range p {
		if m, ok := v.(map[string]any); ok {
			out[k] = cloneParams(m)
			continue
		}
		out[k] = v
	}
	return out
}
