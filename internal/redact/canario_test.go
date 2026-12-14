package redact

// Prueba canario de privacidad (§9.2, v1.2 con C4 y D1; v1.6 con la tabla
// agent_locations). Es el GATE del diseño (§12 orden 2): los fixtures llevan
// secretos falsos sembrados deliberadamente y el canario verifica que JAMÁS
// aparecen en el buffer (agents, samples, cursors, sync_outbox,
// schema_observations, agent_locations) ni en el log del proceso. Barrido
// específico C4: cursors.fuente y agent_id. Caso específico D1: línea
// malformada con secreto → el error solo lleva offset/hash, jamás la línea
// cruda. v1.6 (punto 3): agent_locations es la EXCEPCIÓN SANCIONADA — la
// ruta del proyecto en claro vive SOLO ahí (LOCAL-ONLY); el canario la
// siembra y verifica los dos lados: secretos jamás, ruta jamás fuera.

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

	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/logging"
	"github.com/duvango/mirlum/internal/store"
)

// canarioDir: fixture del canario (testdata raíz del repo).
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
		t.Fatalf("fixture ausente: %v", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("fixture inválido %s: %v", path, err)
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
		t.Fatalf("allowlist del canario inválida: %v", err)
	}

	// --- 1) Parseo del fixture replicando la EXTRACCIÓN REAL del paso 3
	// (cerrado en §12): JSONL → campos → redact. La línea 3 es malformada y
	// contiene un secreto: aquí se ejercita el caso D1. El canario replica
	// la extracción en vez de invocar al parser para que el gate no dependa
	// de un harness concreto; lo que SÍ va por la ruta real es el store
	// (abajo) y el sink de logging.
	raw, err := os.ReadFile(filepath.Join(canarioDir, "canario.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// REENGANCHE DEL CANARIO (§9.2/D1, paso 4 de §12 — cerrado): el "log del
	// proceso" que se barre ahora es el SINK REAL del daemon (log/slog a
	// archivo en el datadir, internal/logging): el canario barre lo que el
	// daemon ESCRIBE de verdad.
	sink, err := logging.Open(filepath.Join(dir, "mirlum.log"), logging.Options{Level: "debug"})
	if err != nil {
		t.Fatalf("sink de logging real: %v", err)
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
			// Lo que el daemon ESCRIBE de verdad al log (D1): solo
			// offset/hash, jamás la línea cruda.
			logger.Error("parse error (D1: offset/hash, jamás la línea cruda)", "err", pe.Error())
			parseErrors = append(parseErrors, pe.Error())
			offset += n
			continue
		}
		muestras = append(muestras, r.Redact(fields))
		offset += n
	}
	if len(parseErrors) != 1 {
		t.Fatalf("el fixture debe contener exactamente 1 línea malformada (caso D1): hay %d", len(parseErrors))
	}
	if len(muestras) != 3 {
		t.Fatalf("canario vacuo: se esperaban 3 muestras válidas, hay %d", len(muestras))
	}

	// La frontera (capa 1) nunca deja pasar un marcador sembrado: si alguien
	// amplía la allowlist y deja pasar un campo con secretos, ESTA aserción
	// (y el barrido del buffer de abajo) falla — el GATE (§9.2).
	for i, m := range muestras {
		for k, v := range m {
			for _, marker := range spec.Markers {
				if strings.Contains(fmt.Sprint(k, "=", v), marker) {
					t.Fatalf("marcador sembrado %q sobrevivió en la salida de redact de la muestra %d: %s=%v", marker, i, k, v)
				}
			}
		}
	}

	// --- 2) Persistir en el buffer real (store, esquema §5 del paso 1).
	dbPath := filepath.Join(dir, "buffer.db")
	st, err := store.Open(dbPath, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	slug := spec.ProjectSlug
	fuenteSegura := key.HMACProject(slug) + "/ses-abc123.jsonl" // C4: ruta RELATIVA con slug hasheado
	agentID := "claude-code:" + fuenteSegura + ":sess-abc123"   // C4: sin rutas en claro

	err = st.WithTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO agents (agent_id, harness, project_hash, first_seen, last_seen) VALUES (?, 'claude-code', ?, 1764806400000, 1764806400000)`,
			agentID, key.HMACProject(slug)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO cursors (fuente, cursor, inode, updated_at) VALUES (?, 'offset=1024', 'file-id-123', 1764806400000)`,
			fuenteSegura); err != nil {
			return err
		}
		// v1.6 (punto 3): agent_locations es la ÚNICA tabla donde la ruta del
		// proyecto en claro está SANCIONADA (LOCAL-ONLY, §5). El canario la
		// escribe como lo hace el pipeline real para verificar los DOS lados:
		// los SECRETOS jamás llegan a ella (barrido de abajo, vía
		// ContractTables) y la ruta no se cuela en NINGÚN otro sitio
		// (aserciones específicas tras el barrido).
		if _, err := tx.Exec(`INSERT INTO agent_locations
			(agent_id, working_directory, host, display_name, updated_at)
			VALUES (?, ?, 'canario-host', ?, 1764806400000)`,
			agentID, slug, slug+" "+"c1234"); err != nil {
			return err
		}
		for i, fields := range muestras {
			s := sampleFromRedacted(agentID, fields)
			if err := s.Validate(); err != nil {
				return fmt.Errorf("muestra %d del canario viola el contrato §1.5: %w", i, err)
			}
			attrs, _ := json.Marshal(s.Attrs)
			res, err := tx.Exec(`INSERT INTO samples (agent_id, ts, model, tokens, estado, confidence, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				s.AgentID, s.Ts, s.Model, s.Tokens, string(s.Estado), string(s.Confidence), string(attrs))
			if err != nil {
				return err
			}
			seq, _ := res.LastInsertId()
			// Ya redactado; entra al outbox EXACTAMENTE como lo escribe el
			// store en producción (S6a): truncado a 8 KB con marcador vía
			// store.TruncatePayload — el gate barre la ruta REAL.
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
		// v1.10: el almacén de dedup H1 también entra en el barrido. Sembrar
		// UNA fila (session_id + id con marcadores VISIBLES) hace que el
		// barrido no sea vacuo: si las tablas quedaran fuera de
		// ContractTables, el canario no las vería y el gate tendría un
		// agujero. Los secretos de arriba siguen prohibidos en ellas.
		if _, err := tx.Exec(`INSERT INTO dedup_sources
			(fuente, first_seen_ms, last_seen_ms, session_id, tool_calls, next_ord, updated_at)
			VALUES (?, 1764806400000, 1764806400000, 'session-canario-dedup-visible', 0, 1, 1764806400000)`,
			fuenteSegura); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dedup_state
			(fuente, id, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, ord)
			VALUES (?, 'msg-canario-dedup-visible', 10, 5, 0, 0, 0)`, fuenteSegura); err != nil {
			return err
		}
		// hash_key_id en meta: SOLO la huella, jamás la clave (§6.2, R8).
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('hash_key_id', ?)`, key.Fingerprint()); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("buffer del canario: %v", err)
	}

	// --- 3) Barrido (§9.2): bytes crudos de buffer.db + -wal + -shm, volcado
	// de TODAS las tablas vía lector readonly (como la CLI, D5), y el archivo
	// de log REAL del sink (§9.2: barrido de los logs del proceso). El sink
	// se cierra antes del barrido para que todo lo bufferizado esté en el
	// archivo. NINGÚN marcador sembrado puede aparecer.
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	logBytes, err := os.ReadFile(sink.Path())
	if err != nil {
		t.Fatalf("archivo de log del sink real ausente: %v", err)
	}
	logs := string(logBytes)
	dbDump, err := dumpBuffer(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Barrido de bytes crudos OBLIGATORIO con escritor vivo (§9.2, D2: la BD
	// viva exige .db/-wal/-shm): este test abre el escritor en ModeWriter
	// (arriba) y ya hubo escritura, así que en WAL los sidecars buffer.db-wal
	// y buffer.db-shm DEBEN existir. Si faltaran, el barrido quedaría
	// incompleto y dejaría de ser gate: se falla con error claro en lugar de
	// reducir el barrido en silencio. Solo se admite omitirlos si NUNCA hubo
	// escritor — condición: ningún handle abierto en ModeWriter (p. ej. el
	// barrido de una BD solo-lectora de la CLI).
	escritorAbierto := true // este test abrió st en store.ModeWriter
	rawFiles := []string{}
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(dbPath + suf)
		if err != nil {
			if os.IsNotExist(err) && suf != "" && !escritorAbierto {
				continue // nunca hubo writer: los sidecars pueden no existir
			}
			if os.IsNotExist(err) {
				t.Fatalf("barrido incompleto: falta %s%s — con escritor WAL abierto los sidecars deben existir y barrerse (§9.2, D2)", dbPath, suf)
			}
			t.Fatal(err)
		}
		rawFiles = append(rawFiles, string(b))
	}
	rawAll := dbDump + "\n" + strings.Join(rawFiles, "\n") + "\n" + logs

	// v1.10 (almacén de dedup por filas): el barrido de dedup_sources /
	// dedup_state NO es vacuo — las filas sembradas ARRIBA deben verse en el
	// volcado de ContractTables. Si estos marcadores no aparecen, las tablas
	// nuevas quedaron fuera del gate de privacidad (§9.2).
	for _, marcador := range []string{"session-canario-dedup-visible", "msg-canario-dedup-visible"} {
		if !strings.Contains(dbDump, marcador) {
			t.Fatalf("el barrido del canario NO ve la fila sembrada de dedup (%q): dedup_sources/dedup_state fuera de ContractTables → gate vacuo (§9.2)", marcador)
		}
	}

	// v1.6 (punto 3): agent_locations es la EXCEPCIÓN SANCIONADA — la ruta
	// del proyecto en claro vive SOLO ahí. Los marcadores que son PARTE de
	// esa ruta sembrada (el slug y sus fragmentos) son marcadores de RUTA;
	// el resto (sk-/mgf-/p4ss/emails/contenido) son SECRETOS y se barren
	// contra TODO (incluida agent_locations, vía dumpBuffer → ContractTables).
	localSolo := slug + " c1234" // exactamente lo que el canario insertó arriba
	esSecreto := func(marker string) bool { return !strings.Contains(localSolo, marker) }

	keyHex := hex.EncodeToString(key.bytes) // la clave en cualquier representación
	// (1) SECRETOS: bytes crudos + volcado COMPLETO + log — NADA puede tenerlos.
	for _, marker := range append(spec.Markers, keyHex) {
		if !esSecreto(marker) {
			continue
		}
		if strings.Contains(rawAll, marker) {
			t.Fatalf("FUGA: marcador sembrado %q aparece en el buffer o en el log del canario (§9.2). "+
				"Si acabas de ampliar la allowlist (§3.1) o tocar redact/store, ahí está el hueco.", marker)
		}
	}
	// (2) RUTAS: todo el volcado MENOS las filas de agent_locations (los bytes
	// crudos del .db/-wal contienen la tabla sancionada y no se pueden filtrar
	// — su cobertura de columnas específicas está en (3) y en 4b) + el log.
	var sinLocations []string
	for _, line := range strings.Split(dbDump, "\n") {
		if !strings.HasPrefix(line, "agent_locations:") {
			sinLocations = append(sinLocations, line)
		}
	}
	rutaSweep := strings.Join(sinLocations, "\n") + "\n" + logs
	for _, marker := range spec.Markers {
		if esSecreto(marker) {
			continue
		}
		if strings.Contains(rutaSweep, marker) {
			t.Fatalf("FUGA de ruta: marcador %q fuera de agent_locations (§9.2/§6.2 v1.6: la ruta en claro vive SOLO en agent_locations y en la tabla local de status)", marker)
		}
	}

	// --- 4) Barrido específico C4: cursors.fuente y agent_id — una ruta con
	// slug de proyecto en claro no debe sobrevivir en esas columnas.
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
				t.Fatalf("C4: ruta/slug en claro sobrevivió en columna (%s): %q", q, v)
			}
		}
		rows.Close()
	}
	// La fuente SÍ debe ser la forma segura: relativa, con slug hasheado.
	var fuente string
	if err := rd.DB().QueryRow(`SELECT fuente FROM cursors`).Scan(&fuente); err != nil {
		t.Fatal(err)
	}
	if fuente != fuenteSegura || fuente == slug {
		t.Fatalf("cursors.fuente = %q, want la forma segura relativa-hasheada %q", fuente, fuenteSegura)
	}

	// --- 4b) v1.6 (punto 3), el otro lado de la excepción SANCIONADA: la
	// ruta en claro SÍ vive en agent_locations (LOCAL-ONLY) y NO aparece en
	// samples/attrs/sync_outbox/cursors/agents ni en el log. Si esto falla,
	// la tabla dejó de ser la única morada de la ruta (§5 v1.6/§6.2).
	var wd, dn string
	if err := rd.DB().QueryRow(`SELECT working_directory, display_name FROM agent_locations WHERE agent_id = ?`, agentID).Scan(&wd, &dn); err != nil {
		t.Fatalf("agent_locations: la fila sembrada no está (el canario no cubre la tabla nueva): %v", err)
	}
	if !strings.Contains(wd, slug) {
		t.Fatalf("agent_locations sin la ruta en claro (el canario sería vacuo para la excepción sancionada): %q", wd)
	}
	if !strings.Contains(dn, "c1234") {
		t.Fatalf("display_name de agent_locations sin la forma '<carpeta> <id corto>': %q", dn)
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
			t.Fatalf("v1.6: la ruta en claro se coló fuera de agent_locations (%s)", q)
		}
	}
	// Y el log del proceso tampoco la lleva (§6.2): los logs ya se barrieron
	// contra los SECRETOS; aquí, la ruta específicamente.
	if strings.Contains(logs, slug) {
		t.Fatalf("v1.6: la ruta en claro apareció en el log del proceso (solo agent_locations y la tabla local de status la llevan)")
	}

	// --- 5) Caso D1: el error del parser registra offset + hash del elemento,
	// JAMÁS la línea cruda ni el secreto que contiene.
	pe := parseErrors[0]
	for _, marker := range spec.Markers {
		if strings.Contains(pe, marker) {
			t.Fatalf("D1: el secreto %q de la línea malformada aparece en el error del parser:\n%s", marker, pe)
		}
	}
	if !strings.Contains(pe, "offset") {
		t.Fatalf("D1: el error no registra offset: %s", pe)
	}
	if !strings.Contains(pe, "elemento") {
		t.Fatalf("D1: el error no registra el hash del elemento: %s", pe)
	}
	// El marcador Bearer de la línea malformada tampoco debe haber alcanzado
	// el buffer por otra vía (ya cubierto arriba) ni el LOG REAL del sink.
	for _, marker := range spec.Markers {
		if strings.Contains(logs, marker) {
			t.Fatalf("D1: el secreto %q apareció en el log del proceso (sink real slog, §9.2)", marker)
		}
	}

	// --- 6) El canario no es vacuo: el buffer guarda las métricas legítimas
	// (modelo, tokens, estado) y la huella de la clave en meta (jamás la clave).
	var n int
	if err := rd.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n); err != nil || n != len(muestras) {
		t.Fatalf("samples = %d (err %v), want %d — el canario debe verificar que el pipeline sigue SIENDO útil", n, err, len(muestras))
	}
	if !strings.Contains(dbDump, "claude-sonnet-4-5") {
		t.Fatal("el canario perdió de vista las métricas legítimas (allowlist demasiado estricta)")
	}
	v, err := rd.GetMeta("hash_key_id")
	if err != nil || v != key.Fingerprint() {
		t.Fatalf("meta.hash_key_id = %q, %v — want la huella %q (§6.2, R8)", v, err, key.Fingerprint())
	}
}

// TestCanarioDetectaFugaSiAllowlistSeRota demuestra (con detección, no con
// pase vacuo) lo que el canario detectaría si alguien ampliara la allowlist
// dejando pasar un campo con secretos (§9.2: "el canario debe fallar SI
// alguien añade un campo a la allowlist que deja pasar un secreto"). Aquí la
// allowlist se rompe A PROPÓSITO y se aserciona que el barrido del buffer ENCUENTRA el marcador sembrado — el detector funciona.
//
// Nota: los NOMBRES DE CREDENCIAL (api_key, token, secret, password, …) ya
// ni siquiera pueden ampliarse: New los rechaza EN CONSTRUCCIÓN (§6.2, A3).
// La fuga demostrable por barrido es un campo con nombre legítimo ("note")
// que carga un secreto de texto libre.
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
	// FRONTERA ROTA: "note" añadida a la allowlist (nombre legítimo). Una
	// credencial ("password") hoy no llega ni a construirse:
	if _, err := New(append(append([]string{}, allowSpec.Allow...), "password"), allowSpec.Hash, key); err == nil {
		t.Fatal("New aceptó la credencial \"password\" en allow — debe rechazarse en construcción (§6.2)")
	}
	rotada := append(append([]string{}, allowSpec.Allow...), "note")
	r, err := New(rotada, allowSpec.Hash, key)
	if err != nil {
		t.Fatalf("la allowlist rota con campo legítimo debería construirse: %v", err)
	}

	// El secreto de texto libre sembrado atraviesa la frontera rota.
	fields := map[string]any{
		"type":  "usage",
		"model": "claude-sonnet-4-5",
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
		"note":  "p4ssCANARIO-7k2mQ",
	}
	out := r.Redact(fields)
	if out["note"] != "p4ssCANARIO-7k2mQ" {
		t.Fatalf("demo rota: el secreto no atravesó la frontera (%v)", out["note"])
	}

	// Persistirlo en un buffer real y barre: el barrido DEBE detectarlo.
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
		t.Fatal("el barrido NO detectó la fuga sembrada: el canario no serviría de gate (§9.2)")
	}
	// Con la allowlist REAL (sin "note"), el mismo barrido queda limpio:
	// esto es exactamente lo que TestCanarioPrivacidad aserciona en verde.
}

// sampleFromRedacted construye la muestra del contrato (§1.5) desde la salida
// de redact (test-only: la construcción real es el paso 4, M1.4).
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

// dumpBuffer vuelca todas las tablas de contrato como texto (como haría el
// barrido de doctor --privacy, §6.2) usando una conexión readonly.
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
