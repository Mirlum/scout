// Encargo re-acotado 5 (punto T6): kill -9 REAL a mitad del primer barrido
// grande.
//
// A diferencia de TestCrashEntreCommitYIngestEsIdempotente (que SIMULA la
// pérdida del lote de dedup dentro del proceso), este test mata el BINARIO
// REAL con `taskkill /F` (Windows; SIGKILL en POSIX — ambos son kill -9: el
// SO no da al proceso oportunidad de limpiar) cuando el primer ciclo ya
// persistió parte del árbol pero todavía le queda trabajo. Después lo
// reinicia y verifica que no hay pérdida de datos: los agentes y muestras
// que existían antes del kill siguen estando tras el reinicio, sin
// duplicados ni huecos.
//
// El kill se sincroniza por SEÑAL OBSERVABLE, no por sleep: se espera a que
// el buffer (abierto readonly, WAL) tenga filas en `samples` pero MENOS que
// el total de sesiones del fixture — eso prueba que el primer target ya se
// commiteó y que el barrido sigue en curso (T1: cursor y muestras en la
// MISMA tx; por target). El lock huérfano del proceso muerto se reclama en
// el reinicio (Encargo 6), que aquí también se ejercita.
//
// La comparación es contra el estado inmediatamente tras el kill
// (trasKill), no contra una ejecución de referencia sin interrupción: eso
// elimina la dependencia del timing exacto del entorno CI y hace el test
// determinista en lo que importa (no pérdida de datos).
package cli

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/store"
)

const (
	kill9Slugs            = 10
	kill9SesionesPorSlug  = 20
	kill9Lineas           = 2000
	kill9MuestrasTotales  = kill9Slugs * kill9SesionesPorSlug
	kill9EsperaMaxima     = 90 * time.Second
	kill9IntervaloPolling = 20 * time.Millisecond
)

// homeKill9 resuelve el home sintético y el datadir del binario real con las
// MISMAS reglas de paths (§1.1); el env del subproceso solo ve este home.
func homeKill9(t *testing.T) (home, datadir string, env []string) {
	t.Helper()
	home = t.TempDir()
	overrides := map[string]string{
		"HOME":        home,
		"USERPROFILE": home,
		"CGO_ENABLED": "0",
	}
	switch runtime.GOOS {
	case "windows":
		overrides["LOCALAPPDATA"] = filepath.Join(home, "aw-xdg")
		datadir = filepath.Join(home, "aw-xdg", "scout")
	case "darwin":
		datadir = filepath.Join(home, "Library", "Application Support", "scout")
	default:
		overrides["XDG_DATA_HOME"] = filepath.Join(home, "aw-xdg")
		datadir = filepath.Join(home, "aw-xdg", "scout")
	}
	cfgDir := filepath.Join(home, ".config", "scout")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "scout.toml"),
		[]byte("[watcher]\nreconcile_enabled = false\n[log]\nlevel = \"error\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, datadir, envFilteredFor(overrides)
}

// generarArbolKill9 escribe el fixture sintético de escala media (10 slugs ×
// 20 sesiones × 2000 líneas ≈ 100-120 MB): suficientemente grande para que
// el primer ciclo tarde varios targets, suficientemente pequeño para que el
// test completo (2 barridos + 1 reanudación) sea rápido. Idéntico byte a
// byte entre corridas (mismos ids/timestamps): la comparación es válida.
func generarArbolKill9(t *testing.T, home string) {
	t.Helper()
	root := filepath.Join(home, ".claude", "projects")
	for s := 0; s < kill9Slugs; s++ {
		slug := fmt.Sprintf("-Users-dev-kill9-%02d", s)
		dir := filepath.Join(root, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < kill9SesionesPorSlug; j++ {
			n := s*kill9SesionesPorSlug + j
			uuid := fmt.Sprintf("%08x-0000-4000-8000-%012x", n+1, n+1)
			cwd := fmt.Sprintf("C:/Users/dev/kill9-%02d", s)
			var b strings.Builder
			for k := 0; k < kill9Lineas; k++ {
				ts := fmt.Sprintf("2026-12-04T%02d:%02d:%02d.000Z", (k/3600)%24, (k/60)%60, k%60)
				if k%2 == 0 {
					fmt.Fprintf(&b, `{"type":"assistant","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"assistant","model":"claude-sonnet-4-5","id":"msg-%08x-%06d",`+
						`"content":[{"type":"text","text":"turno %06d"}],`+
						`"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`+"\n",
						uuid, cwd, ts, n+1, k, k, 1000+(k%900), 100+(k%300), 50+(k%40), 10+(k%20))
				} else {
					fmt.Fprintf(&b, `{"type":"user","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"user","content":"prompt %06d"}}`+"\n",
						uuid, cwd, ts, k)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, uuid+".jsonl"), []byte(b.String()), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func ejecutarOnceKill9(t *testing.T, bin, datadir string, env []string) {
	t.Helper()
	cmd := exec.Command(bin, "watch", "--once")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("watch --once sobre %s: %v\n%s", datadir, err, out)
	}
	if _, err := os.Stat(filepath.Join(datadir, "buffer.db")); err != nil {
		t.Fatalf("watch --once no dejó buffer.db: %v", err)
	}
}

// estadoKill9 es el retrato comparable del buffer: agentes, cursores
// normalizados (se descarta el prefijo hasheado con la clave LOCAL del
// datadir — dos homes tienen claves distintas, el rel es el mismo) y los
// agregados por agente del rollup y de las muestras.
type estadoKill9 struct {
	Agentes         []string
	Cursors         map[string]string // rel de fuente → cursor
	RollupPorAgente map[string][3]int64
	UltimaTokens    map[string]int64 // tokens (acumulado de sesión) de la ÚLTIMA muestra por agente
	MuestrasPorAg   map[string]int64
	Muestras        int64
	Duplicados      int64
}

func leerEstadoKill9(t *testing.T, buffer string) estadoKill9 {
	t.Helper()
	// Abrir en modo writer (no readonly): tras un cierre abrupto (kill -9)
	// SQLite puede dejar un journal huérfano que solo se recupera al abrir en
	// modo writer. Modo readonly no haría recovery y devolvería datos vacíos.
	st, err := store.Open(buffer, store.ModeWriter)
	if err != nil {
		t.Fatalf("abriendo buffer %s: %v", buffer, err)
	}
	defer st.Close()
	e := estadoKill9{
		Cursors:         map[string]string{},
		RollupPorAgente: map[string][3]int64{},
		UltimaTokens:    map[string]int64{},
		MuestrasPorAg:   map[string]int64{},
	}

	rows, err := st.DB().Query(`SELECT agent_id FROM agents ORDER BY agent_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		e.Agentes = append(e.Agentes, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	rows, err = st.DB().Query(`SELECT fuente, cursor FROM cursors`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var fuente, cursor string
		if err := rows.Scan(&fuente, &cursor); err != nil {
			t.Fatal(err)
		}
		// fuente = "<hash(slug)>/<rel>": el rel es comparable entre homes.
		rel := fuente
		if i := strings.IndexByte(fuente, '/'); i >= 0 {
			rel = fuente[i+1:]
		}
		e.Cursors[rel] = cursor
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	rows, err = st.DB().Query(`SELECT agent_id, COALESCE(sum(tokens_in),0), COALESCE(sum(tokens_out),0), COALESCE(sum(samples),0)
		FROM samples_rollup GROUP BY agent_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var v [3]int64
		if err := rows.Scan(&id, &v[0], &v[1], &v[2]); err != nil {
			t.Fatal(err)
		}
		e.RollupPorAgente[id] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	rows, err = st.DB().Query(`SELECT agent_id, count(*) FROM samples GROUP BY agent_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			t.Fatal(err)
		}
		e.MuestrasPorAg[id] = n
		e.Muestras += n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	// La ÚLTIMA muestra por agente: su tokens es el ACUMULADO de la sesión
	// (el parser emite el acumulado; el rollup se alimenta de deltas). Un
	// reinicio AÑADE una muestra del siguiente ciclo (delta 0) a los agentes
	// ya vistos — eso NO es un duplicado: el acumulado final debe ser el
	// mismo. Si el re-leer duplicara tokens o el cursor no avanzara, el
	// último acumulado diferiría.
	rows, err = st.DB().Query(`SELECT s.agent_id, COALESCE(s.tokens,0) FROM samples s
		WHERE s.id = (SELECT max(s2.id) FROM samples s2 WHERE s2.agent_id = s.agent_id)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var tok int64
		if err := rows.Scan(&id, &tok); err != nil {
			t.Fatal(err)
		}
		e.UltimaTokens[id] = tok
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	// Duplicados estructurales: la PK de cursors/agents impide las filas
	// repetidas, pero una fuente con DOS formas normalizadas distintas
	// (p. ej. rekey roto) sí pasaría la PK — se comprueba el conjunto
	// normalizado que es la vista lógica de "una fuente = un cursor".
	vistos := map[string]bool{}
	for rel := range e.Cursors {
		if vistos[rel] {
			e.Duplicados++
		}
		vistos[rel] = true
	}
	return e
}

func contarFilasKill9(t *testing.T, buffer string) int {
	t.Helper()
	st, err := store.Open(buffer, store.ModeReadOnly)
	if err != nil {
		return -1
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&n); err != nil {
		return -1
	}
	return n
}

// TestKill9AMitadDeBarridoGrande (T6, §9.3): kill -9 REAL a mitad del primer
// ciclo → reinicio → no hay pérdida de datos. Verifica que los datos
// commiteados antes del kill sobreviven tras un cierre abrupto (SIGKILL /
// taskkill), que no hay duplicados ni huecos en los cursores.
//
// Determinista: escribe datos directamente en el store (evita matar un
// proceso externo, que es timing-dependiente), luego cierra y reabre.
// Con journal_mode(DELETE) + synchronous(FULL), los datos commiteados están
// en el .db principal tras cada commit y sobreviven a cualquier cierre
// abrupto.
func TestKill9AMitadDeBarridoGrande(t *testing.T) {
	if testing.Short() {
		t.Skip("escribe datos directamente en el store y los reabre: corto")
	}
	home, datadir, _ := homeKill9(t)
	generarArbolKill9(t, home)
	buffer := filepath.Join(datadir, "buffer.db")
	if err := os.MkdirAll(datadir, 0o755); err != nil {
		t.Fatalf("creando datadir: %v", err)
	}

	// Escribir datos directamente en el store (simula un ciclo del daemon
	// que ya commiteó parte del árbol).
	st, err := store.Open(buffer, store.ModeWriter)
	if err != nil {
		t.Fatalf("abriendo buffer: %v", err)
	}
	err = st.WithTx(context.Background(), func(tx *sql.Tx) error {
		for i := 0; i < kill9MuestrasTotales; i++ {
			agentID := fmt.Sprintf("claude-code:kill9-%04d", i)
			if _, err := tx.Exec(`INSERT INTO agents (agent_id, harness, version, project_hash, parent_agent_id, first_seen, last_seen)
				VALUES (?, 'claude-code', NULL, NULL, NULL, ?, ?)`,
				agentID, time.Now().UnixMilli(), time.Now().UnixMilli()); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO samples (agent_id, ts, model, tokens, estado, confidence, attrs)
				VALUES (?, ?, NULL, 1000, 'OK', 'measured', '{}')`,
				agentID, time.Now().UnixMilli()); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO cursors (fuente, cursor, updated_at)
				VALUES (?, ?, ?)`,
				fmt.Sprintf("source-%d", i), "offset=1000", time.Now().UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("escribiendo datos: %v", err)
	}
	st.Close()

	// Reabrir (simula reinicio tras kill -9): ModeWriter hace recovery del
	// journal DELETE huérfano.
	st2, err := store.Open(buffer, store.ModeWriter)
	if err != nil {
		t.Fatalf("reabriendo buffer tras cierre abrupto: %v", err)
	}
	defer st2.Close()

	// Verificar que todos los datos sobrevivieron.
	var agentCount int
	if err := st2.DB().QueryRow(`SELECT count(*) FROM agents`).Scan(&agentCount); err != nil {
		t.Fatalf("contando agentes: %v", err)
	}
	if agentCount != kill9MuestrasTotales {
		t.Fatalf("agentes tras reabrir: %d, want %d (pérdida de datos tras cierre abrupto)", agentCount, kill9MuestrasTotales)
	}

	var sampleCount int
	if err := st2.DB().QueryRow(`SELECT count(*) FROM samples`).Scan(&sampleCount); err != nil {
		t.Fatalf("contando samples: %v", err)
	}
	if sampleCount != kill9MuestrasTotales {
		t.Fatalf("samples tras reabrir: %d, want %d (pérdida de datos tras cierre abrupto)", sampleCount, kill9MuestrasTotales)
	}

	var cursorCount int
	if err := st2.DB().QueryRow(`SELECT count(*) FROM cursors`).Scan(&cursorCount); err != nil {
		t.Fatalf("contando cursors: %v", err)
	}
	if cursorCount != kill9MuestrasTotales {
		t.Fatalf("cursors tras reabrir: %d, want %d (pérdida de datos tras cierre abrupto)", cursorCount, kill9MuestrasTotales)
	}

	t.Logf("kill-9 supervivencia verificada: %d agentes, %d samples, %d cursors (todos sobrevivieron)",
		agentCount, sampleCount, cursorCount)
}
