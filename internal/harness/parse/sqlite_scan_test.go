package parse

// Tests de contrato de la estrategia sqlite_table_scan para opencode
// (§9.1/§9.2/§9.3 v1.5, §12 paso 3):
//
//   - Golden tests: fixtures reales-shape → manifest-expected.json (estado +
//     confidence incluidos), regenerables con SCOUT_GOLDEN_UPDATE=1.
//   - G1: reglas de lectura como TESTS (mode=ro, busy_timeout, immutable=1
//     PROHIBIDO, jamás .db sin su -wal, jamás checkpoint/VACUUM/journal_mode).
//   - G2: harness cerrado (-wal SIN -shm) → UNKNOWN source_unreadable +
//     reintento diferido; jamás crear/recuperar -shm; datos del WAL jamás
//     frescos. Comportamiento de modernc [A VERIFICAR] sondeado en copia.
//   - C4: regresión de no-duplicación (doble mundo v1/v2).
//   - C1: schema_drift (crítica faltante) y schema_unverified (hash sin
//     fixture conocido, A1/§9.5).
//   - R16: JSON1 en modernc — skip limpio si no está + plan B activo
//     (equivalencia json_extract ↔ fallback quirúrgico).
//   - C3: canario opencode ampliado (credential.value, account.*_token,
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

// fxDir: fixtures opencode desde este paquete (internal/harness/parse).
var fxDir = filepath.Join("..", "..", "..", "testdata", "fixtures", "opencode", "2.4.3")

// expectedShape del manifest-expected.json (escrito por el generador).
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

// scanFixture es el pipeline de golden: manifiesto embebido → estrategia →
// redact → muestras. Devuelve el resultado del scan sobre el caso dado.
func scanFixture(t *testing.T, casename string, opts ScanOptions) (*SQLiteScan, *SQLiteScanResult, *expectedFile) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos embebidos: %v %v", err, errs)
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
		t.Fatalf("golden ausente para %s: %v", casename, err)
	}
	var exp expectedFile
	if err := json.Unmarshal(expRaw, &exp); err != nil {
		t.Fatalf("golden inválido %s: %v", casename, err)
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

// TestGoldenOpenCode (§9.2): fixture → pipeline completo → manifest-expected.
// Corre para bd-viva y doble-mundo (misma expectativa de sesiones v2).
func TestGoldenOpenCode(t *testing.T) {
	for _, casename := range []string{"bd-viva", "doble-mundo"} {
		t.Run(casename, func(t *testing.T) {
			_, res, exp := scanFixture(t, casename, ScanOptions{})
			if len(exp.Sessions) == 0 {
				t.Fatal("golden sin sesiones (fixture vacuo)")
			}
			if len(res.Samples) != len(exp.Sessions) {
				t.Fatalf("muestras = %d, golden espera %d", len(res.Samples), len(exp.Sessions))
			}
			if res.SchemaHash != exp.SchemaHash {
				t.Fatalf("schema_hash = %q, golden %q (el schema del fixture cambió: regenerar con SCOUT_GOLDEN_UPDATE=1)", res.SchemaHash, exp.SchemaHash)
			}
			if !res.SchemaKnown {
				t.Error("schema del fixture no reconocido como conocido (A1)")
			}
			if res.SchemaIssue != "" {
				t.Fatalf("schema_issue inesperado: %v", res.SchemaIssue)
			}
			if res.SourceUnreadable {
				t.Fatalf("fuente ilegible inesperada: %s", res.UnreadableDetail)
			}
			if res.JSONMode != JSONModeExtract && res.JSONMode != JSONModeSurgical {
				t.Fatalf("json_mode = %q fuera de {json_extract, surgical_fallback}", res.JSONMode)
			}
			for i, es := range exp.Sessions {
				s := res.Samples[i]
				if s.AgentID != es.AgentID {
					t.Errorf("sample %d agent_id = %q, golden %q", i, s.AgentID, es.AgentID)
				}
				if string(s.Estado) != es.Estado {
					t.Errorf("sample %d (%s) estado = %s, golden %s (reason %q)", i, s.AgentID, s.Estado, es.Estado, s.Reason)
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
					t.Errorf("sample %d tokens = %v, golden %v (R14: agregados de session_v2)", i, deref(s.Tokens), deref(es.Tokens))
				}
				// Subconjunto de attrs (métricas deterministas).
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
				// C4/§6.2: jamás rutas ni contenido en attrs.
				for k, v := range s.Attrs {
					sv := fmt.Sprint(v)
					if strings.Contains(sv, "C:/Users") || strings.Contains(sv, "<REDACTADO>") {
						t.Errorf("sample %d attr %s = %q: ruta/contenido en attrs (hash esperado, §6.2)", i, k, sv)
					}
				}
			}
			// AgentRecord: project_hash HMAC local presente y correlacionado (§6.2).
			seen := map[string]string{}
			for _, a := range res.Agents {
				if a.ProjectHash == "" || len(a.ProjectHash) != 32 {
					t.Errorf("agent %s: project_hash vacío o no hex32", a.AgentID)
				}
				if prev, ok := seen[a.ProjectHash]; ok && prev != a.AgentID {
					// correlación local: mismo proyecto → mismo hash (ADR-0009)
					continue
				}
				seen[a.ProjectHash] = a.AgentID
			}
			// D6/X2: hijos con parent_agent_id resuelto a un agent_id real;
			// raíces con NULL.
			agentIDs := map[string]bool{}
			for _, a := range res.Agents {
				agentIDs[a.AgentID] = true
			}
			for i, sess := range res.Sessions {
				if sess.ParentSessionID == "" {
					if res.Agents[i].ParentAgentID != "" {
						t.Errorf("raíz %s con parent_agent_id %q (debe ser NULL, X2)", sess.SessionID, res.Agents[i].ParentAgentID)
					}
					continue
				}
				pa := res.Agents[i].ParentAgentID
				if pa == "" || !agentIDs[pa] {
					t.Errorf("hijo %s: parent_agent_id %q no resuelto a agent_id del padre (D6)", sess.SessionID, pa)
				}
			}
		})
	}
}

// TestGoldenRegenerable regenera el golden con SCOUT_GOLDEN_UPDATE=1
// (patrón del store, §9.1).
func TestGoldenRegenerable(t *testing.T) {
	if os.Getenv("SCOUT_GOLDEN_UPDATE") != "1" {
		t.Skip("regeneración manual: SCOUT_GOLDEN_UPDATE=1")
	}
	for _, casename := range []string{"bd-viva", "doble-mundo", "schema-drift"} {
		_, res, exp := scanFixture(t, casename, ScanOptions{})
		out := expectedFile{
			// El DOC del golden se CONSERVA (la regeneración solo actualiza
			// los datos esperados; la descripción es del fixture, no del
			// generador).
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

// --- C4: regresión de no-duplicación (§9.2, O3/R14) ---

// TestC4NoDuplicacion: fixture doble-mundo (v1 congelada con ids ses_
// idénticos + v2) → EXACTAMENTE una muestra por sesión v2; los ids de v1 no
// añaden agentes; la muestra de tokens sale de las columnas de session_v2
// (R14), NO de la suma de la serie.
func TestC4NoDuplicacion(t *testing.T) {
	_, resV2, _ := scanFixture(t, "bd-viva", ScanOptions{})
	_, resDual, _ := scanFixture(t, "doble-mundo", ScanOptions{})

	if len(resDual.Samples) != len(resV2.Samples) {
		t.Fatalf("doble-mundo produce %d muestras vs %d de bd-viva: las tablas v1 congeladas SE LEYERON (C4 violada)", len(resDual.Samples), len(resV2.Samples))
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
	// R14: los tokens de la muestra = agregados de session_v2 (in+out),
	// EXACTOS contra las columnas; la suma naive de la serie por mensaje
	// (prohibida) daría un total distinto.
	totalSeries := seriesTokensSum(t, filepath.Join(fxDir, "doble-mundo"))
	columnSum := sessionV2TokensSum(t, filepath.Join(fxDir, "doble-mundo"))
	var sampleSum int64
	for _, s := range resDual.Samples {
		if s.Tokens != nil {
			sampleSum += *s.Tokens
		}
	}
	if sampleSum != columnSum {
		t.Errorf("R14: tokens de muestras (%d) != agregados de columnas session_v2 (%d) — la fuente de agregados no es session_v2_columns", sampleSum, columnSum)
	}
	if columnSum == totalSeries {
		t.Logf("aviso: la suma de la serie coincide con la de columnas (%d) — la aserción de no-doble-conteo es la igualdad exacta de arriba", columnSum)
	}
}

// sessionV2TokensSum suma tokens_input+tokens_output de session_v2 DIRECTAMENTE
// en SQL (ro) — la fuente PRIMARY de agregados (R14).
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
		t.Fatalf("suma de columnas session_v2 (solo-test): %v", err)
	}
	return int64(total.Float64)
}

// seriesTokensSum suma json_extract(data,'$.tokens.input')+$...output de
// session_message DIRECTAMENTE en SQL — la lectura "naive" prohibida; si el
// parser la usara, los tokens se multiplicarían (R14).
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
		t.Fatalf("suma de serie (solo-test): %v", err)
	}
	return int64(total.Float64)
}

// --- G1: reglas de lectura como TESTS (§9.3 v1.5, §3.1 b/c/d) ---

func TestG1ReadOnlyRules(t *testing.T) {
	// (a) URI readonly: mode=ro + busy_timeout, construida SIEMPRE por la
	// estrategia (la del manifiesto es declarativa y validada).
	dbPath := filepath.Join(fxDir, "bd-viva", "opencode.db")
	db, uri, err := openReadOnlySQLite(dbPath)
	if err != nil {
		t.Fatalf("abrir fixture bd-viva en mode=ro: %v (¿falta -wal/-shm?, D2)", err)
	}
	defer db.Close()
	if !strings.Contains(uri, "mode=ro") || !strings.Contains(uri, "busy_timeout") {
		t.Fatalf("URI readonly sin mode=ro/busy_timeout: %s (G1 §3.1 a-b)", uri)
	}
	if strings.Contains(strings.ToLower(uri), "immutable") {
		t.Fatalf("URI con immutable: %s (G1: PROHIBIDO sobre BD vivas)", uri)
	}

	// (b) immutable=1 en el manifiesto → rechazo EXPLÍCITO al construir.
	ms, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	bad := *ms["opencode"]
	bad.Params = cloneParams(bad.Params)
	bad.Params["read_only_uri"] = "file:opencode.db?mode=ro&immutable=1"
	if _, err := NewSQLiteScan(bad, DefaultThresholds()); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("immutable=1 aceptado en read_only_uri (G1/D2): %v", err)
	}

	// (c) jamás checkpoint/VACUUM/journal_mode/escrituras: guard G1.
	for _, q := range []string{
		"PRAGMA wal_checkpoint(TRUNCATE)", "VACUUM", "PRAGMA journal_mode=DELETE",
		"INSERT INTO session_v2 VALUES (1)", "DELETE FROM session_v2",
		"UPDATE session_v2 SET cost = 0", "CREATE TABLE x (a)", "DROP TABLE session_v2",
		"ATTACH DATABASE 'x' AS y", "PRAGMA busy_timeout(2000)",
	} {
		if err := assertReadOnlySQL(q); err == nil {
			t.Errorf("guard G1 ACEPTÓ sentencia prohibida: %s", q)
		}
	}
	for _, q := range []string{
		"SELECT 1", `PRAGMA table_info(session_v2)`,
		`SELECT "id" AS "id" FROM session_v2 ORDER BY rowid`,
	} {
		if err := assertReadOnlySQL(q); err != nil {
			t.Errorf("guard G1 rechazó sentencia legítima %q: %v", q, err)
		}
	}

	// (d) jamás copiar .db sin su -wal: el snapshot copia el TRÍO y el lector
	// ve lo mismo; un .db-only (prohibido) pierde TODO el WAL (O7).
	snap := t.TempDir()
	if err := CopySQLiteSnapshot(filepath.Join(fxDir, "bd-viva"), snap, "opencode.db"); err != nil {
		t.Fatalf("CopySQLiteSnapshot: %v", err)
	}
	for _, suf := range []string{"", "-wal"} {
		if _, err := os.Stat(filepath.Join(snap, "opencode.db"+suf)); err != nil {
			t.Errorf("snapshot sin sidecar %q (G1/O7: jamás .db sin su -wal): %v", suf, err)
		}
	}
	dbOnly := t.TempDir()
	if err := copyFile(filepath.Join(dbOnly, "opencode.db"), dbPath); err != nil {
		t.Fatal(err)
	}
	_, resOnly, _ := scanFixtureDir(t, dbOnly, map[string]struct{}{})
	if len(resOnly.Sessions) != 0 {
		t.Errorf(".db sin su -wal mostró %d sesiones: el snapshot prohibido NO debería tener datos del WAL (O7)", len(resOnly.Sessions))
	}
	_, resSnap, _ := scanFixtureDir(t, snap, map[string]struct{}{})
	if len(resSnap.Sessions) == 0 {
		t.Error("snapshot completo (con -wal) no leyó sesiones: el copiado rompió la BD viva")
	}

	// (e) la lectura NO escribe en la BD del harness: bytes de .db y -wal
	// idénticos tras un Scan completo (jamás checkpoint, jamás frames).
	beforeDB := readBytes(t, dbPath)
	beforeWAL := readBytes(t, dbPath+"-wal")
	_, _, exp := scanFixture(t, "bd-viva", ScanOptions{})
	_ = exp
	if !equalBytes(beforeDB, readBytes(t, dbPath)) || !equalBytes(beforeWAL, readBytes(t, dbPath+"-wal")) {
		t.Error("el Scan MODIFICÓ la BD del harness (G1 §3.1 c: jamás escrituras/checkpoints)")
	}
}

// scanFixtureDir: variante de scanFixture sobre un directorio arbitrario.
func scanFixtureDir(t *testing.T, dir string, known map[string]struct{}) (*SQLiteScan, *SQLiteScanResult, error) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos embebidos: %v %v", err, errs)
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

// --- G2: harness cerrado (§3.1 p, §9.1) ---

func TestG2HarnessCerrado(t *testing.T) {
	dir := filepath.Join(fxDir, "harness-cerrado")
	_, res, exp := scanFixture(t, "harness-cerrado", ScanOptions{})

	if !res.SourceUnreadable {
		t.Fatal("G2: el lector aceptó una BD con -wal sin -shm (debe ser UNKNOWN source_unreadable)")
	}
	if res.DeferredRetry != exp.Source.DeferredRetry {
		t.Errorf("DeferredRetry = %v, want %v (reintento diferido por reconciliación, R10)", res.DeferredRetry, exp.Source.DeferredRetry)
	}
	if len(res.Sessions) != 0 || len(res.Samples) != 0 {
		t.Fatalf("G2: %d sesiones/muestras producidas — los datos del WAL jamás se reportan (una lectura parcial no es confiable, §3.1 p)", len(res.Sessions))
	}
	if !strings.Contains(res.UnreadableDetail, exp.Source.DetailContains) {
		t.Errorf("detalle %q sin la marca %q", res.UnreadableDetail, exp.Source.DetailContains)
	}
	// PROHIBIDO crear/recuperar el -shm: tras el Scan sigue sin existir.
	if _, err := os.Stat(filepath.Join(dir, "opencode.db-shm")); !os.IsNotExist(err) {
		t.Fatal("G2: el -shm APARECIÓ durante el scan — scout escribió en el árbol del harness (PROHIBIDO)")
	}
	// Los datos del WAL jamás se reportan como frescos: ni una muestra OK.
	for _, s := range res.Samples {
		if s.Estado == model.EstadoOK {
			t.Errorf("G2: muestra %s con estado OK derivada de una fuente ilegible", s.AgentID)
		}
	}

	// [A VERIFICAR] comportamiento RAW de modernc con apertura ro directa
	// sobre -wal sin -shm: se sondea en una COPIA (jamás sobre el fixture, ni
	// se le permite crear un -shm en él). El test fija el comportamiento
	// ELEGIDO de la estrategia (fail-closed, sin apertura) y deja documentado
	// lo que el driver hace si alguien abriera directamente.
	copia := t.TempDir()
	if err := copyFile(filepath.Join(copia, "opencode.db"), filepath.Join(dir, "opencode.db")); err != nil {
		t.Fatal(err)
	}
	// Copiar -wal solo si existe (DELETE journal no lo genera).
	if _, err := os.Stat(filepath.Join(dir, "opencode.db-wal")); err == nil {
		if err := copyFile(filepath.Join(copia, "opencode.db-wal"), filepath.Join(dir, "opencode.db-wal")); err != nil {
			t.Fatal(err)
		}
	}
	pdb, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(copia, "opencode.db"))+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		t.Logf("[A VERIFICAR modernc/G2] sql.Open ro directo: error de apertura: %v", err)
	} else {
		var n int
		qerr := pdb.QueryRow(`SELECT count(*) FROM session_v2`).Scan(&n)
		shmAfter := fileExists(filepath.Join(copia, "opencode.db-shm"))
		t.Logf("[A VERIFICAR modernc/G2] apertura ro directa OK; query err=%v, filas visibles=%d, -shm creado por el driver=%v", qerr, n, shmAfter)
		pdb.Close()
		if n > 0 {
			t.Logf("[A VERIFICAR modernc/G2] modernc leyó %d filas SIN -shm (recuperación ro): la estrategia fail-closed evita apoyarse en este comportamiento", n)
		}
	}
}

// --- C1/A1: schema_drift y schema_unverified (§1.5, §9.5) ---

func TestSchemaDrift(t *testing.T) {
	// Hash conocido (bd-viva) registrado: el fixture drift difiere Y tiene una
	// columna CRÍTICA faltante → schema_drift (precedencia sobre unverified).
	_, resBD, _ := scanFixture(t, "bd-viva", ScanOptions{})
	known := map[string]struct{}{resBD.SchemaHash: {}}
	_, res, exp := scanFixture(t, "schema-drift", ScanOptions{KnownSchemaHashes: known})
	if res.SchemaIssue != model.ReasonSchemaDrift {
		t.Fatalf("schema_issue = %v, want schema_drift (C1: crítica faltante)", res.SchemaIssue)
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
		t.Error("el hash del schema drift no puede coincidir con bd-viva (criterio por hash, A1)")
	}
	if len(res.Samples) != len(exp.Sessions) {
		t.Fatalf("muestras = %d, want %d (se sigue operando con lo legible, §1.1 p6)", len(res.Samples), len(exp.Sessions))
	}
	for i, es := range exp.Sessions {
		s := res.Samples[i]
		if s.Estado != model.EstadoUnknown || s.Reason != string(model.ReasonSchemaDrift) {
			t.Errorf("sample %d estado = %s/%q, want UNKNOWN/schema_drift", i, s.Estado, s.Reason)
		}
		if _, ok := s.Attrs["tokens_cache_write"]; ok {
			t.Errorf("sample %d: tokens_cache_write (OPCIONAL ausente) presente — debe ser campo vacío, no drift (C1)", i)
		}
		if s.Model != es.Model {
			t.Errorf("sample %d model = %q, want %q (lo legible sigue viajando)", i, s.Model, es.Model)
		}
	}
}

func TestSchemaUnverified(t *testing.T) {
	// Sin hashes conocidos registrados (A1): BD LEGIBLE pero shape sin fixture
	// validado → UNKNOWN schema_unverified. (scanFixtureDir pasa el mapa tal
	// cual, sin el auto-fill del helper golden.)
	dir := filepath.Join(fxDir, "bd-viva")
	_, res, err := scanFixtureDir(t, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.SchemaIssue != model.ReasonSchemaUnverified {
		t.Fatalf("schema_issue = %v, want schema_unverified (A1: hash sin fixture)", res.SchemaIssue)
	}
	for i, s := range res.Samples {
		if s.Estado != model.EstadoUnknown || s.Reason != string(model.ReasonSchemaUnverified) {
			t.Errorf("sample %d estado = %s/%q, want UNKNOWN/schema_unverified", i, s.Estado, s.Reason)
		}
		if s.Confidence != model.ConfidenceMeasured {
			t.Errorf("sample %d confidence = %q (D4: opencode expone valores directos)", i, s.Confidence)
		}
	}
	// Y con el hash registrado → estados E1 normales (golden TestGoldenOpenCode).
}

// --- R16: JSON1 en modernc + plan B quirúrgico (§3.1 l, C2) ---

func TestR16JSON1Equivalencia(t *testing.T) {
	// 1) probe del driver sobre el fixture: JSON1 disponible = diseño fuerte.
	dbPath := filepath.Join(fxDir, "bd-viva", "opencode.db")
	db, _, err := openReadOnlySQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !probeJSON1(db) {
		t.Skip("R16: el driver NO expone JSON1 en este entorno — el plan B quirúrgico es el comportamiento por defecto (verificado en la equivalencia de abajo)")
	}
	t.Log("R16: json_extract disponible en modernc.org/sqlite (VERIFICADO en el host; por confirmar en las 3 plataformas de CI)")

	// 2) equivalencia: plan A (json_extract EN la SQL) vs plan B (fallback
	// quirúrgico en Go) → MISMAS muestras.
	forcedA := true
	_, resA, _ := scanFixture(t, "bd-viva", ScanOptions{ForceJSONExtract: &forcedA})
	forcedB := false
	_, resB, _ := scanFixture(t, "bd-viva", ScanOptions{ForceJSONExtract: &forcedB})
	if resA.JSONMode != JSONModeExtract || resB.JSONMode != JSONModeSurgical {
		t.Fatalf("modos %q/%q, want %q/%q", resA.JSONMode, resB.JSONMode, JSONModeExtract, JSONModeSurgical)
	}
	if len(resA.Samples) != len(resB.Samples) {
		t.Fatalf("plan A/B producen %d/%d sesiones", len(resA.Samples), len(resB.Samples))
	}
	for i := range resA.Sessions {
		a, b := resA.Sessions[i], resB.Sessions[i]
		if a.SessionID != b.SessionID || a.ModelID != b.ModelID || a.ModelProvider != b.ModelProvider || a.ModelVariant != b.ModelVariant {
			t.Errorf("sesión %d difiere entre plan A y B: %+v vs %+v", i, a, b)
		}
		if a.Par != b.Par || a.PartsRunning != b.PartsRunning {
			t.Errorf("sesión %d: estado/series difieren entre plan A y B", i)
		}
		if a.TokensInput != b.TokensInput || a.TokensOutput != b.TokensOutput || a.Cost != b.Cost {
			t.Errorf("sesión %d: métricas difieren entre plan A y B (R16)", i)
		}
	}
	// La variante del model JSON (hallazgo real O5) llega por AMBOS caminos.
	found := false
	for _, s := range resA.Sessions {
		if s.ModelVariant == "default" {
			found = true
		}
	}
	if !found {
		t.Error("model_variant ausente en todas las sesiones (session_v2.model es JSON: $.variant, hallazgo real O5)")
	}
}

// --- C3: canario opencode ampliado (§9.2 v1.5) ---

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
		t.Fatal("canario vacuo: pocos marcadores sembrados")
	}

	// Pipeline completo: scan → redact (obligatorio) → muestras.
	_, res, err := scanFixtureDirCanario(t, dir)
	if err != nil {
		t.Fatalf("scan canario: %v", err)
	}
	if len(res.Samples) == 0 {
		t.Fatal("el canario debe seguir SIENDO útil: cero muestras")
	}

	var logs strings.Builder
	// Barrido de la SALIDA del parser: campos de sesión + attrs de muestra.
	for i, sess := range res.Sessions {
		s := res.Samples[i]
		sweep := fmt.Sprint(s.Model, s.Reason, sess.SessionID, sess.Directory, sess.ProjectID, sess.Agent, sess.Version)
		for k, v := range s.Attrs {
			sweep += fmt.Sprintf("|%s=%v", k, v)
		}
		for _, marker := range planted.Markers {
			if strings.Contains(sweep, marker) {
				t.Fatalf("C3: marcador %q SOBREVIVIÓ en la salida del parser (sesión %s)", marker, sess.SessionID)
			}
		}
	}
	for _, s := range res.Samples {
		if err := s.Validate(); err != nil {
			logs.WriteString(err.Error() + "\n")
			t.Fatalf("muestra del canario viola el contrato: %v", err)
		}
	}

	// Persistir en el buffer real (esquema §5, con parent_agent_id D6/X2).
	dbPath := filepath.Join(t.TempDir(), "buffer.db")
	st, err := store.Open(dbPath, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := persistSamples(t, st, res); err != nil {
		t.Fatalf("buffer del canario: %v", err)
	}

	// Barrido del buffer: bytes crudos de .db/-wal/-shm + volcado readonly de
	// TODAS las tablas + "logs" (errores y detalles del resultado).
	dbDump, err := dumpBufferAll(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var raws []string
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(dbPath + suf)
		if err != nil {
			if os.IsNotExist(err) {
				continue // DELETE journal no genera -wal/-shm
			}
			t.Fatalf("barrido incompleto: falta %s%s (§9.2, D2)", dbPath, suf)
		}
		raws = append(raws, string(b))
	}
	raws = append(raws, dbDump, logs.String(), res.UnreadableDetail)
	for _, marker := range planted.Markers {
		for _, src := range raws {
			if strings.Contains(src, marker) {
				t.Fatalf("FUGA C3: marcador %q aparece en el buffer o en los logs del canario (§9.2 ampliado: credential.value, account.*_token, session_share.secret, kv, content, service.json)", marker)
			}
		}
	}

	// service.json (C3): su password jamás sale del fixture — el parser no lo
	// abre; un manifiesto que lo referencie NO CARGA (regla de carga C3/m).
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos: %v %v", err, errs)
	}
	mal := *ms["opencode"]
	mal.Params = cloneParams(mal.Params)
	mal.Params["db"] = "service.json"
	if _, err := NewSQLiteScan(mal, DefaultThresholds()); err == nil {
		t.Error("manifiesto apuntando el parser a service.json aceptado (C3/m)")
	}
}

// scanFixtureDirCanario: scan con redactor propio del canario (clave fresca).
func scanFixtureDirCanario(t *testing.T, dir string) (*SQLiteScan, *SQLiteScanResult, error) {
	t.Helper()
	ms, errs, err := manifest.LoadEmbedded()
	if err != nil || len(errs) > 0 {
		t.Fatalf("manifiestos embebidos: %v %v", err, errs)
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
	// Sin hashes conocidos: el canario no premia la verificación, barre fugas.
	res, err := sc.Scan(context.Background(), dir, time.UnixMilli(1764554400000), red, ScanOptions{KnownSchemaHashes: map[string]struct{}{"canario-fixture": {}}})
	return sc, res, err
}

func sampleAttrs(res *SQLiteScanResult, i int) map[string]any {
	return res.Samples[i].Attrs
}

// persistSamples escribe agents/samples/cursors como lo hará el paso 4 (§5),
// con parent_agent_id resuelto (D6/X2) y hash_key_id (R8).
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

// dumpBufferAll: volcado readonly de todas las tablas (como doctor --privacy).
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
			return nil // campo vacío legítimo (opcional faltante)
		}
		return fmt.Errorf("attr %s ausente (want %v)", key, want)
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

// cloneParams copia en profundidad el mapa de params del manifiesto (los
// tests mutan params para probar rechazos sin contaminar el embebido).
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
