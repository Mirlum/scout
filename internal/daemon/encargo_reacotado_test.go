// Encargo re-acotado 5 (puntos 1 y 6): seguridad del ciclo con el almacén
// de dedup POR FILAS.
//
//   - Punto 1 (idempotencia por cursor): la ventana entre el COMMIT de
//     muestras/cursor (PersistCycle, UNA tx) y el lote de dedup (por target)
//     es SEGURA — el cursor es quien gobierna el re-leer: simular la pérdida
//     total del lote (crash entre ambos commits) y verificar que el
//     reinicio NO duplica ni pierde tokens.
//   - Punto 6 (rotación/truncado/file-id): con el nuevo almacén, el reset
//     (H1: reescrito más pequeño que el cursor) y el cambio de file-id
//     (Windows) dejan las filas de dedup LIMPIAS — sin huérfanos.
package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/aggregate"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
)

// escribirTranscript escribe un transcript claude-code sintético: UNA línea
// assistant por turno con message.id ÚNICO y usage fijo 10/5.
func escribirTranscript(t *testing.T, path string, ids []string) {
	t.Helper()
	var b strings.Builder
	for i, id := range ids {
		ts := fmt.Sprintf("2026-12-04T10:%02d:00.000Z", i)
		fmt.Fprintf(&b, `{"type":"assistant","sessionId":"s-rot","isSidechain":false,"cwd":"C:/Users/dev/proyecto","timestamp":%q,`+
			`"message":{"role":"assistant","model":"claude-sonnet-4-5","id":%q,`+
			`"content":[{"type":"text","text":"turno"}],`+
			`"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`+"\n",
			ts, id)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// daemónDePrueba arma el Daemon in-proc sobre un buffer temporal (patrón de
// TestRekeyEstadoDedupSobrevivePasada).
func daemonDePrueba(t *testing.T, dir string) (*Daemon, *store.Store) {
	t.Helper()
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("manifiesto claude-code ausente")
	}
	key, err := redact.LoadOrCreate(filepath.Join(dir, "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := parse.NewJSONLScan(*m, parse.Thresholds{})
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	def := config.Defaults()
	dedup := aggregate.NewDedupStateStore(st, "", def.Aggregate.DedupStateCap, def.Aggregate.DedupStateTotalCap)
	d := &Daemon{
		store: st, key: key, dedup: dedup,
		baselines: map[string]aggregate.Cumulative{},
		host:      "test-host",
	}
	hp := &harnessPipeline{man: m, redactor: redactor, jsonl: scan, installed: true}
	d.pipelines = []*harnessPipeline{hp}
	return d, st
}

func rollupTokensDe(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var tok int64
	if err := st.DB().QueryRow(`SELECT COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	return tok
}

// idsDeDedup lista los ids de fila de una fuente en el almacén.
func idsDeDedup(t *testing.T, st *store.Store, fuente string) map[string]bool {
	t.Helper()
	rows, err := st.DB().Query(`SELECT id FROM dedup_state WHERE fuente = ?`, fuente)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// assertSinHuerfanos: la tabla de filas y la de fuentes están en espejo
// (cada fila pertenece a una fuente registrada y cada fuente tiene filas).
func assertSinHuerfanos(t *testing.T, st *store.Store) {
	t.Helper()
	var huerfanos int
	if err := st.DB().QueryRow(`SELECT count(*) FROM dedup_state d
		WHERE NOT EXISTS (SELECT 1 FROM dedup_sources s WHERE s.fuente = d.fuente)`).Scan(&huerfanos); err != nil {
		t.Fatal(err)
	}
	if huerfanos != 0 {
		t.Fatalf("%d filas de dedup con fuente inexistente (huérfanas)", huerfanos)
	}
	var vacias int
	if err := st.DB().QueryRow(`SELECT count(*) FROM dedup_sources s
		WHERE NOT EXISTS (SELECT 1 FROM dedup_state d WHERE d.fuente = s.fuente)`).Scan(&vacias); err != nil {
		t.Fatal(err)
	}
	if vacias != 0 {
		t.Fatalf("%d fuentes sin filas de dedup (meta huérfana)", vacias)
	}
}

// TestCrashEntreCommitYIngestEsIdempotente (punto 1): el cursor avanza en
// la MISMA tx que las muestras (evidencia en store/write_cycle_test.go);
// el lote de dedup va DESPUÉS, por target — la ventana entre ambos commits
// es segura: al perder el lote completo (crash simulado), el reinicio con
// el cursor ya avanzado NO relee (cursor manda), NO duplica y NO pierde.
func TestCrashEntreCommitYIngestEsIdempotente(t *testing.T) {
	dir := t.TempDir()
	slugDir := filepath.Join(dir, "p1")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fuenteRel := "11111111-2222-4333-8444-555555555555.jsonl"
	escribirTranscript(t, filepath.Join(slugDir, fuenteRel),
		[]string{"msg-a", "msg-b", "msg-c", "msg-d"})
	d, st := daemonDePrueba(t, dir)
	ctx := context.Background()
	now := time.Now()

	// PASADA 1: muestras+cursor commiteados; el lote de dedup aterrizado.
	if _, err := d.cicloJSONLTarget(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	tok1 := rollupTokensDe(t, st) // 4 turnos × 15 = 60
	if tok1 != 60 {
		t.Fatalf("rollup tras pasada 1 = %d, want 60", tok1)
	}

	// CRASH SIMULADO entre ambos commits: el lote de dedup se pierde POR
	// COMPLETO (el SQL vuelve al estado previo a la pasada — como deja un
	// rollback/crash de esa tx; las muestras y el cursor quedan).
	fuente := fuenteSegura(d.key, "p1") + "/" + fuenteRel
	for _, q := range []string{
		`DELETE FROM dedup_state WHERE fuente = ?`,
		`DELETE FROM dedup_sources WHERE fuente = ?`,
	} {
		if _, err := st.DB().Exec(q, fuente); err != nil {
			t.Fatal(err)
		}
	}

	// REINICIO (nueva instancia = daemon de arranque en frío: carga por
	// demanda encuentra el almacén SIN la fuente) + PASADA 2 sin líneas
	// nuevas: el cursor está al final → NO se relee nada → delta 0 → el
	// rollup NO crece (sin duplicados).
	d.dedup = aggregate.NewDedupStateStore(st, "",
		config.Defaults().Aggregate.DedupStateCap, config.Defaults().Aggregate.DedupStateTotalCap)
	if n, err := d.cicloJSONLTarget(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	} else if n != 1 {
		t.Fatalf("pasada 2 produjo %d muestras, want 1 (una por sesión por pasada)", n)
	}
	if tok := rollupTokensDe(t, st); tok != tok1 {
		t.Fatalf("rollup creció tras el crash+reinicio: %d → %d (¡duplicados! el cursor debió gobernar el re-leer)", tok1, tok)
	}

	// PASADA 3 con líneas NUEVAS: solo el consumo nuevo entra al rollup
	// (los 4 turnos viejos ya contados NO se re-atribuyen): 60 + 2×15 = 90.
	escribirTranscript(t, filepath.Join(slugDir, fuenteRel),
		[]string{"msg-a", "msg-b", "msg-c", "msg-d", "msg-e", "msg-f"})
	if _, err := d.cicloJSONLTarget(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	if tok := rollupTokensDe(t, st); tok != 90 {
		t.Fatalf("rollup tras la actividad nueva = %d, want 90 (60 ya contados + 30 nuevos; sin huecos ni duplicados)", tok)
	}
	assertSinHuerfanos(t, st)
}

// TestRotacionYFileIdLimpianFilas (punto 6): el reset por reescritura bajo
// el cursor (H1) y el cambio de file-id (Windows: delete+recreate) dejan
// el almacén por filas LIMPIO — las filas de ids que ya no existen se
// borran por la dif (sin entradas huérfanas acumuladas).
func TestRotacionYFileIdLimpianFilas(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("file-id NTFS y re-derivación de cursor tras delete+recreate son específicos de Windows")
	}
	dir := t.TempDir()
	slugDir := filepath.Join(dir, "p1")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nombre := "11111111-2222-4333-8444-555555555555.jsonl"
	ruta := filepath.Join(slugDir, nombre)
	escribirTranscript(t, ruta, []string{"msg-a", "msg-b", "msg-c", "msg-d"})
	d, st := daemonDePrueba(t, dir)
	ctx := context.Background()
	now := time.Now()

	// PASADA 1: 4 ids en el almacén.
	if _, err := d.cicloJSONLTarget(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	fuente := fuenteSegura(d.key, "p1") + "/" + nombre
	if ids := idsDeDedup(t, st, fuente); len(ids) != 4 {
		t.Fatalf("filas de dedup tras pasada 1 = %d, want 4", len(ids))
	}
	stR1, _ := d.dedup.State(fuente)
	if stR1 == nil || len(stR1.Usage) != 4 {
		t.Fatalf("estado tras pasada 1: %+v", stR1)
	}
	var inode1 string
	if err := st.DB().QueryRow(`SELECT COALESCE(inode,'') FROM cursors WHERE fuente = ?`, fuente).Scan(&inode1); err != nil {
		t.Fatal(err)
	}

	// ROTACIÓN (H1): el transcript se REESCRIBE más pequeño que el cursor →
	// reset del estado → la dif borra las filas de ids que ya no existen.
	escribirTranscript(t, ruta, []string{"msg-a", "msg-b"})
	if _, err := d.cicloJSONLTarget(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	stR2, _ := d.dedup.State(fuente)
	if stR2 == nil || len(stR2.Usage) != 2 {
		t.Fatalf("estado tras el reset = %+v, want 2 ids (estado fresco, sin consolidación heredada)", stR2)
	}
	ids := idsDeDedup(t, st, fuente)
	if len(ids) != 2 || ids["msg-c"] || ids["msg-d"] {
		t.Fatalf("filas huérfanas tras el reset: %v (los ids del estado anterior debían borrarse por la dif)", ids)
	}
	assertSinHuerfanos(t, st)

	// FILE-ID (Windows): delete + recreate → nuevo file-id NTFS; el cursor
	// se re-deriva (re-parse completo) y el almacén sigue limpio.
	if err := os.Remove(ruta); err != nil {
		t.Fatal(err)
	}
	escribirTranscript(t, ruta, []string{"msg-x", "msg-y", "msg-z"})
	if _, err := d.cicloJSONLTarget(ctx, d.pipelines[0], slugDir, now, false, nil); err != nil {
		t.Fatal(err)
	}
	stR3, _ := d.dedup.State(fuente)
	if stR3 == nil || len(stR3.Usage) != 3 {
		t.Fatalf("estado tras el file-id nuevo = %+v, want 3 ids", stR3)
	}
	ids = idsDeDedup(t, st, fuente)
	if len(ids) != 3 || ids["msg-a"] || ids["msg-b"] {
		t.Fatalf("filas huérfanas tras el cambio de file-id: %v", ids)
	}
	var inode2 string
	if err := st.DB().QueryRow(`SELECT COALESCE(inode,'') FROM cursors WHERE fuente = ?`, fuente).Scan(&inode2); err != nil {
		t.Fatal(err)
	}
	if inode1 != "" && inode2 != "" && inode1 == inode2 {
		t.Fatalf("el file-id NO cambió tras delete+recreate (%s) — en %s el file-id nativo debía re-derivarse", inode1, runtime.GOOS)
	}
	assertSinHuerfanos(t, st)
}
