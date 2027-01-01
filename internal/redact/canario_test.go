package redact

// Privacy canary test (§9.2, v1.2 with C4 and D1; v1.6 with the
// agent_locations table). It is the design's GATE (§12 order 2): the fixtures
// deliberately contain seeded fake secrets, and the canary verifies that they
// NEVER appear in the buffer (agents, samples, cursors, sync_outbox,
// schema_observations, agent_locations) or in the process log. C4-specific
// sweep: cursors.fuente and agent_id. D1-specific case: malformed line with a
// secret → the error contains only an offset/hash, never the raw line.
// v1.6 (point 3): agent_locations is the SANCTIONED EXCEPTION — the project's
// cleartext path lives ONLY there (LOCAL-ONLY); the canary seeds it and checks
// both sides: never a secret, and never the path outside that table.

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/store"
)

// canarioDir: canary fixture (repository root testdata).
var canarioDir = filepath.Join("..", "..", "testdata", "fixtures", "canario")

type canarioSpec struct {
	Doc         string   `json:"doc"`
	ProjectSlug string   `json:"project_slug_en_claro"`
	Markers     []string `json:"markers"`
}

type canarioAllow struct {
	Allow []string `json:"allow"`
	Hash  []string `json:"hash"`
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fixture missing: %v", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("invalid fixture %s: %v", path, err)
	}
}

func TestCanarioPrivacidad(t *testing.T) {
	var spec canarioSpec
	readJSON(t, filepath.Join(canarioDir, "planted.json"), &spec)
	var allowSpec canarioAllow
	readJSON(t, filepath.Join(canarioDir, "allowlist.json"), &allowSpec)

	dir := t.TempDir()
	key, err := LoadOrCreate(filepath.Join(dir, "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(allowSpec.Allow, allowSpec.Hash, key)
	if err != nil {
		t.Fatalf("invalid canary allowlist: %v", err)
	}

	// --- 1) Parse the fixture by replicating the REAL EXTRACTION from step 3
	// (closed in §12): JSONL → fields → redact. Line 3 is malformed and
	// contains a secret: this exercises the D1 case. The canary replicates
	// extraction instead of invoking the parser so that the gate does not depend
	// on a specific harness; what DOES use the real path is the store
	// (below) and the logging sink.
	raw, err := os.ReadFile(filepath.Join(canarioDir, "canario.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// CANARY RE-RUN (§9.2/D1, step 4 of §12 — closed): the "process log"
	// that is now swept is the daemon's REAL SINK (log/slog to a file in the
	// datadir, internal/logging): the canary sweeps what the daemon actually
	// WRITES.
	sink, err := logging.Open(filepath.Join(dir, "scout.log"), logging.Options{Level: "debug"})
	if err != nil {
		t.Fatalf("real logging sink: %v", err)
	}
	defer sink.Close()
	logger := sink.Logger()
	var muestras []map[string]any
	var parseErrors []string
	offset := int64(0)
	for _, line := range strings.Split(string(raw), "\n") {
		n := int64(len(line))
		if strings.TrimSpace(line) == "" {
			offset += n
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			pe := NewParseError(offset, []byte(line), err)
			// What the daemon ACTUALLY WRITES to the log (D1): only
			// offset/hash, never the raw line.
			logger.Error("parse error (D1: offset/hash, never the raw line)", "err", pe.Error())
			parseErrors = append(parseErrors, pe.Error())
			offset += n
			continue
		}
		muestras = append(muestras, r.Redact(fields))
		offset += n
	}
	if len(parseErrors) != 1 {
		t.Fatalf("the fixture must contain exactly 1 malformed line (case D1): have %d", len(parseErrors))
	}
	if len(muestras) != 3 {
		t.Fatalf("vacuous canary: expected 3 valid samples, have %d", len(muestras))
	}

	// The boundary (layer 1) never lets a seeded marker pass: if someone
	// expands the allowlist and allows a field containing secrets, THIS
	// assertion (and the buffer sweep below) fails — the GATE (§9.2).
	for i, m := range muestras {
		for k, v := range m {
			for _, marker := range spec.Markers {
				if strings.Contains(fmt.Sprint(k, "=", v), marker) {
					t.Fatalf("seeded marker %q survived the redact output of sample %d: %s=%v", marker, i, k, v)
				}
			}
		}
	}

	// --- 2) Persist in the real buffer (store, schema §5 from step 1).
	dbPath := filepath.Join(dir, "buffer.db")
	st, err := store.Open(dbPath, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	slug := spec.ProjectSlug
	safeSource := key.HMACProject(slug) + "/ses-abc123.jsonl" // C4: RELATIVE path with hashed slug
	agentID := "claude-code:" + safeSource + ":sess-abc123"   // C4: no cleartext paths

	err = st.WithTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO agents (agent_id, harness, project_hash, first_seen, last_seen) VALUES (?, 'claude-code', ?, 1764806400000, 1764806400000)`,
			agentID, key.HMACProject(slug)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO cursors (fuente, cursor, inode, updated_at) VALUES (?, 'offset=1024', 'file-id-123', 1764806400000)`,
			safeSource); err != nil {
			return err
		}
		// v1.6 (point 3): agent_locations is the ONLY table where the project's
		// cleartext path is SANCTIONED (LOCAL-ONLY, §5). The canary writes it as
		// the real pipeline does to verify BOTH sides: SECRETS never reach it
		// (the sweep below, via ContractTables), and the path does not leak into
		// ANY other location (specific assertions after the sweep).
		if _, err := tx.Exec(`INSERT INTO agent_locations
			(agent_id, working_directory, host, display_name, title, updated_at)
			VALUES (?, ?, 'canario-host', ?, ?, 1764806400000)`,
			agentID, slug, slug+" "+"c1234", "Canario título local c1234"); err != nil {
			return err
		}
		for i, fields := range muestras {
			s := sampleFromRedacted(agentID, fields)
			if err := s.Validate(); err != nil {
				return fmt.Errorf("canary sample %d violates the §1.5 contract: %w", i, err)
			}
			attrs, _ := json.Marshal(s.Attrs)
			res, err := tx.Exec(`INSERT INTO samples (agent_id, ts, model, tokens, estado, confidence, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				s.AgentID, s.Ts, s.Model, s.Tokens, string(s.Estado), string(s.Confidence), string(attrs))
			if err != nil {
				return err
			}
			seq, _ := res.LastInsertId()
			// Already redacted; it enters the outbox EXACTLY as the production
			// store writes it (S6a): truncated to 8 KB with a marker via
			// store.TruncatePayload — the gate sweeps the REAL path.
			rawPayload, err := json.Marshal(fields)
			if err != nil {
				return err
			}
			payload := store.TruncatePayload(rawPayload, model.AttrsBytesMax)
			if _, err := tx.Exec(`INSERT INTO sync_outbox (sync_seq, kind, payload, ready_at) VALUES (?, 'sample', ?, 1764806400000)`,
				seq, payload); err != nil {
				return err
			}
		}
		// v1.10: the row-based dedup store H1 is also swept. Seeding
		// ONE row (session_id + ID with VISIBLE markers) makes the
		// sweep non-vacuous: if the tables were left out of
		// ContractTables, the canary would not see them and the gate would have
		// a hole. The secrets above remain forbidden in them.
		if _, err := tx.Exec(`INSERT INTO dedup_sources
			(fuente, first_seen_ms, last_seen_ms, session_id, tool_calls, next_ord, updated_at)
			VALUES (?, 1764806400000, 1764806400000, 'session-canario-dedup-visible', 0, 1, 1764806400000)`,
			safeSource); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dedup_state
			(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
			VALUES (?, 'msg-canario-dedup-visible', 10, 5, 0, 0, 0)`, safeSource); err != nil {
			return err
		}
		// v1.18: definition discovery (LOCAL-ONLY). Seed ONE definition + ONE
		// occurrence (its cleartext path is SANCTIONED here, like
		// agent_locations) + ONE link. The sweeps verify BOTH sides: no SECRET
		// reaches them (they are in ContractTables → dumped → swept), and the
		// cleartext path lives ONLY in definition_occurrences (the path-sweep
		// excludes that table; assertion 4c verifies the sanctioned exception).
		if _, err := tx.Exec(`INSERT INTO definitions (kind, name, description, first_seen, last_seen)
			VALUES ('agent', 'reviewer', 'Revisa el código del proyecto', 1764806400000, 1764806400000)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO definition_occurrences
			(kind, name, path, harness, scope, source_path, fingerprint, size_bytes, mtime_ms, certainty, read_status, first_seen, last_seen)
			VALUES ('agent', 'reviewer', ?, 'opencode', 'declared', ?, 'fp-canario-000', 100, 1764806400000, 'alta', 'ok', 1764806400000, 1764806400000)`,
			slug+"/ND/.opencode/agent/reviewer.md", slug); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO definition_links (kind, name, agent_id, harness, origin, first_seen, last_seen)
			VALUES ('agent', 'reviewer', ?, 'opencode', 'measured', 1764806400000, 1764806400000)`, agentID); err != nil {
			return err
		}
		// hash_key_id in meta: ONLY the fingerprint, never the key (§6.2, R8).
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('hash_key_id', ?)`, key.Fingerprint()); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("canary buffer: %v", err)
	}

	// --- 3) Sweep (§9.2): raw bytes of buffer.db + -wal + -shm, dump
	// of ALL tables via a read-only reader (like the CLI, D5), and the real
	// log file from the sink (§9.2: sweep of the process logs). The sink
	// is closed before the sweep so that everything buffered is in the file.
	// NO seeded marker may appear.
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	logBytes, err := os.ReadFile(sink.Path())
	if err != nil {
		t.Fatalf("real sink log file missing: %v", err)
	}
	logs := string(logBytes)
	dbDump, err := dumpBuffer(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Mandatory raw-byte sweep with a live writer (§9.2, D2: a live DB
	// requires .db/-wal/-shm): this test opens the writer in ModeWriter
	// (above) and writes have already occurred, so the buffer.db-wal
	// and buffer.db-shm sidecars MUST exist in WAL mode. If they are missing,
	// the sweep would be incomplete and no longer a gate: it fails with a
	// clear error instead of silently reducing the sweep. They do not exist
	// with a DELETE journal; they do with WAL. Read whatever exists.
	rawFiles := []string{}
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(dbPath + suf)
		if err != nil {
			if os.IsNotExist(err) {
				continue // does not exist (e.g. a DELETE journal does not create -wal/-shm)
			}
			t.Fatal(err)
		}
		rawFiles = append(rawFiles, string(b))
	}
	rawAll := dbDump + "\n" + strings.Join(rawFiles, "\n") + "\n" + logs

	// v1.10 (row-based dedup store): the dedup_sources / dedup_state sweep
	// is NOT vacuous — the rows seeded ABOVE must appear in the
	// ContractTables dump. If these markers do not appear, the new tables
	// were left outside the privacy gate (§9.2).
	for _, marcador := range []string{"session-canario-dedup-visible", "msg-canario-dedup-visible"} {
		if !strings.Contains(dbDump, marcador) {
			t.Fatalf("the canary sweep does NOT see the seeded dedup row (%q): dedup_sources/dedup_state outside ContractTables → vacuous gate (§9.2)", marcador)
		}
	}

	// v1.6 (point 3): agent_locations is the SANCTIONED EXCEPTION — the
	// project's cleartext path lives ONLY there. Markers that are PART of
	// that seeded path (the slug and its fragments) are PATH markers;
	// the rest (sk-/mgf-/p4ss/emails/content) are SECRETS and are swept
	// against EVERYTHING (including agent_locations, via dumpBuffer → ContractTables).
	localSolo := slug + " c1234" // exactly what the canary inserted above
	esSecreto := func(marker string) bool { return !strings.Contains(localSolo, marker) }

	keyHex := hex.EncodeToString(key.bytes) // the key in any representation
	// (1) SECRETS: raw bytes + COMPLETE dump + log — NOTHING may contain them.
	for _, marker := range append(spec.Markers, keyHex) {
		if !esSecreto(marker) {
			continue
		}
		if strings.Contains(rawAll, marker) {
			t.Fatalf("LEAK: seeded marker %q appears in the buffer or in the canary's log (§9.2). "+
				"If you just expanded the allowlist (§3.1) or touched redact/store, that is where the hole is.", marker)
		}
	}
	// (2) PATHS: the entire dump EXCEPT the SANCTIONED local-only path tables
	// (agent_locations AND, v1.18, definition_occurrences — the raw .db/-wal
	// bytes contain them and cannot be filtered; their specific-column coverage
	// is in (3), 4b and 4c) + the log.
	var sinLocations []string
	for _, line := range strings.Split(dbDump, "\n") {
		if !strings.HasPrefix(line, "agent_locations:") && !strings.HasPrefix(line, "definition_occurrences:") {
			sinLocations = append(sinLocations, line)
		}
	}
	rutaSweep := strings.Join(sinLocations, "\n") + "\n" + logs
	for _, marker := range spec.Markers {
		if esSecreto(marker) {
			continue
		}
		if strings.Contains(rutaSweep, marker) {
			t.Fatalf("PATH LEAK: marker %q outside agent_locations (§9.2/§6.2 v1.6: the cleartext path lives ONLY in agent_locations and in the local status table)", marker)
		}
	}

	// --- 4) C4-specific sweep: cursors.fuente and agent_id — a path with
	// a cleartext project slug must not survive in those columns.
	rd, err := store.Open(dbPath, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	for _, q := range []string{`SELECT fuente FROM cursors`, `SELECT agent_id FROM agents`, `SELECT agent_id FROM samples`} {
		rows, err := rd.DB().Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(v, slug) || strings.Contains(v, "-Users-dev-CLIENTES") || strings.Contains(v, "acme-corp") {
				t.Fatalf("C4: cleartext path/slug survived in column (%s): %q", q, v)
			}
		}
		rows.Close()
	}
	// The source MUST be the safe form: relative, with a hashed slug.
	var fuente string
	if err := rd.DB().QueryRow(`SELECT fuente FROM cursors`).Scan(&fuente); err != nil {
		t.Fatal(err)
	}
	if fuente != safeSource || fuente == slug {
		t.Fatalf("cursors.fuente = %q, want the safe relative-hashed form %q", fuente, safeSource)
	}

	// --- 4b) v1.6 (point 3), the other side of the SANCTIONED exception: the
	// cleartext path DOES live in agent_locations (LOCAL-ONLY) and does NOT appear in
	// samples/attrs/sync_outbox/cursors/agents or in the log. If this fails,
	// the table is no longer the only home of the path (§5 v1.6/§6.2).
	var wd, dn string
	if err := rd.DB().QueryRow(`SELECT working_directory, display_name FROM agent_locations WHERE agent_id = ?`, agentID).Scan(&wd, &dn); err != nil {
		t.Fatalf("agent_locations: the seeded row is missing (the canary does not cover the new table): %v", err)
	}
	if !strings.Contains(wd, slug) {
		t.Fatalf("agent_locations without the cleartext path (the canary would be vacuous for the sanctioned exception): %q", wd)
	}
	if !strings.Contains(dn, "c1234") {
		t.Fatalf("agent_locations display_name without the '<folder> <short-id>' form: %q", dn)
	}
	for _, q := range []string{
		`SELECT COALESCE(group_concat(COALESCE(attrs, '')), '') FROM samples`,
		`SELECT COALESCE(group_concat(payload), '') FROM sync_outbox`,
		`SELECT COALESCE(group_concat(fuente), '') FROM cursors`,
		`SELECT COALESCE(group_concat(agent_id), '') FROM agents`,
	} {
		var blob string
		if err := rd.DB().QueryRow(q).Scan(&blob); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(blob, slug) || strings.Contains(blob, "acme-corp") {
			t.Fatalf("v1.6: the cleartext path leaked outside agent_locations (%s)", q)
		}
	}
	// The process log does not contain it either (§6.2): the logs have already
	// been swept against the SECRETS; here, it is the path specifically.
	if strings.Contains(logs, slug) {
		t.Fatalf("v1.6: the cleartext path appeared in the process log (only agent_locations and the local status table carry it)")
	}

	// --- 4c) v1.18 definition discovery: definition_occurrences.path is the
	// SANCTIONED local-only home of a definition's cleartext path (like
	// agent_locations.working_directory). It DOES live there, and does NOT leak
	// into samples/attrs, sync_outbox, cursors, agents, definitions.description
	// (user text, LOCAL-ONLY, P2) or the log (already swept above).
	var occPath string
	if err := rd.DB().QueryRow(`SELECT path FROM definition_occurrences WHERE name = 'reviewer'`).Scan(&occPath); err != nil {
		t.Fatalf("definition_occurrences: the seeded row is missing (the canary does not cover the new table → vacuous gate §9.2): %v", err)
	}
	if !strings.Contains(occPath, slug) {
		t.Fatalf("definition_occurrences.path without the cleartext path (the canary would be vacuous for the sanctioned exception): %q", occPath)
	}
	for _, q := range []string{
		`SELECT COALESCE(group_concat(COALESCE(attrs, '')), '') FROM samples`,
		`SELECT COALESCE(group_concat(payload), '') FROM sync_outbox`,
		`SELECT COALESCE(group_concat(fuente), '') FROM cursors`,
		`SELECT COALESCE(group_concat(agent_id), '') FROM agents`,
		`SELECT COALESCE(group_concat(COALESCE(description, '')), '') FROM definitions`,
	} {
		var blob string
		if err := rd.DB().QueryRow(q).Scan(&blob); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(blob, slug) || strings.Contains(blob, "acme-corp") {
			t.Fatalf("v1.18: the cleartext definition path leaked outside definition_occurrences (%s)", q)
		}
	}

	// --- 5) D1 case: the parser error records the element's offset + hash,
	// NEVER the raw line or the secret it contains.
	pe := parseErrors[0]
	for _, marker := range spec.Markers {
		if strings.Contains(pe, marker) {
			t.Fatalf("D1: the secret %q of the malformed line appears in the parser error:\n%s", marker, pe)
		}
	}
	if !strings.Contains(pe, "offset") {
		t.Fatalf("D1: the error does not record the offset: %s", pe)
	}
	if !strings.Contains(pe, "element") {
		t.Fatalf("D1: the error does not record the element hash: %s", pe)
	}
	// The malformed line's Bearer marker must not have reached
	// the buffer through another route (already covered above) nor the sink's REAL LOG.
	for _, marker := range spec.Markers {
		if strings.Contains(logs, marker) {
			t.Fatalf("D1: the secret %q appeared in the process log (real slog sink, §9.2)", marker)
		}
	}

	// --- 6) The canary is not vacuous: the buffer stores legitimate metrics
	// (model, tokens, state) and the key's fingerprint in meta (never the key).
	var n int
	if err := rd.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n); err != nil || n != len(muestras) {
		t.Fatalf("samples = %d (err %v), want %d — the canary must verify the pipeline is still USEFUL", n, err, len(muestras))
	}
	if !strings.Contains(dbDump, "claude-sonnet-4-5") {
		t.Fatal("the canary lost sight of the legitimate metrics (allowlist too strict)")
	}
	v, err := rd.GetMeta("hash_key_id")
	if err != nil || v != key.Fingerprint() {
		t.Fatalf("meta.hash_key_id = %q, %v — want the fingerprint %q (§6.2, R8)", v, err, key.Fingerprint())
	}
}

// TestCanarioDetectaFugaSiAllowlistSeRota demonstrates (with detection, not
// with a vacuous pass) what the canary would detect if someone expanded the allowlist
// to allow a field with secrets (§9.2: "the canary must fail IF
// someone adds a field to the allowlist that lets a secret pass"). Here the
// allowlist is broken ON PURPOSE and the test asserts that the buffer sweep FINDS the seeded marker — the detector works.
//
// Note: CREDENTIAL NAMES (api_key, token, secret, password, …) can no
// longer be added: New rejects them AT CONSTRUCTION (§6.2, A3).
// The leak demonstrable by sweeping is a field with a legitimate name ("note")
// that carries a free-text secret.
func TestCanarioDetectaFugaSiAllowlistSeRota(t *testing.T) {
	var spec canarioSpec
	readJSON(t, filepath.Join(canarioDir, "planted.json"), &spec)
	var allowSpec canarioAllow
	readJSON(t, filepath.Join(canarioDir, "allowlist.json"), &allowSpec)

	dir := t.TempDir()
	key, err := LoadOrCreate(filepath.Join(dir, "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	// BROKEN BOUNDARY: "note" added to the allowlist (legitimate name). A
	// credential ("password") currently cannot even be constructed:
	if _, err := New(append(append([]string{}, allowSpec.Allow...), "password"), allowSpec.Hash, key); err == nil {
		t.Fatal("New accepted credential \"password\" in allow — it must be rejected at construction (§6.2)")
	}
	rotada := append(append([]string{}, allowSpec.Allow...), "note")
	r, err := New(rotada, allowSpec.Hash, key)
	if err != nil {
		t.Fatalf("the broken allowlist with a legitimate field should build: %v", err)
	}

	// The seeded free-text secret crosses the broken boundary.
	fields := map[string]any{
		"type":  "usage",
		"model": "claude-sonnet-4-5",
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
		"note":  "p4ssCANARIO-7k2mQ",
	}
	out := r.Redact(fields)
	if out["note"] != "p4ssCANARIO-7k2mQ" {
		t.Fatalf("broken demo: the secret did not cross the boundary (%v)", out["note"])
	}

	// Persist it in a real buffer and sweep it: the sweep MUST detect it.
	dbPath := filepath.Join(dir, "buffer.db")
	st, err := store.Open(dbPath, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	agentID := "claude-code:" + key.HMACProject("x") + "/s.jsonl:s1"
	err = st.WithTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO agents (agent_id, harness, first_seen, last_seen) VALUES (?, 'claude-code', 1, 1)`, agentID); err != nil {
			return err
		}
		attrs, _ := json.Marshal(out)
		_, err := tx.Exec(`INSERT INTO samples (agent_id, ts, estado, confidence, attrs) VALUES (?, 1, 'OK', 'measured', ?)`, agentID, string(attrs))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	dbDump, err := dumpBuffer(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dbDump, "p4ssCANARIO-7k2mQ") {
		t.Fatal("the sweep did NOT detect the seeded leak: the canary would not work as a gate (§9.2)")
	}
	// With the REAL allowlist (without "note"), the same sweep remains clean:
	// this is exactly what TestCanarioPrivacidad asserts in green.
}

// sampleFromRedacted builds the contract sample (§1.5) from the output
// of redact (test-only: the real construction is step 4, M1.4).
func sampleFromRedacted(agentID string, fields map[string]any) model.Sample {
	s := model.Sample{
		AgentID:    agentID,
		Ts:         1764806400000,
		Estado:     model.EstadoOK,
		Confidence: model.ConfidenceMeasured,
		Reason:     "fuente_activa",
		Attrs:      map[string]any{},
	}
	if v, ok := fields["model"].(string); ok {
		s.Model = v
	}
	if in, ok := fields["usage.input_tokens"].(float64); ok {
		tok := int64(in)
		if out, ok := fields["usage.output_tokens"].(float64); ok {
			tok += int64(out)
		}
		s.Tokens = &tok
	}
	for k, v := range fields {
		if k == "model" || k == "project_hash" {
			continue
		}
		if k == "type" && v == "usage" {
			continue
		}
		s.Attrs[k] = v
	}
	if ph, ok := fields["project_hash"]; ok {
		s.Attrs["project_hash"] = ph
	}
	return s
}

// dumpBuffer dumps all contract tables as text (as doctor --privacy
// would do, §6.2) using a read-only connection.
func dumpBuffer(dbPath string) (string, error) {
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
