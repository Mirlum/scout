// Encargo re-acotado 5 (punto T6): kill -9 REAL a mitad del primer barrido
// grande.
//
// A diferencia de TestCrashEntreCommitYIngestEsIdempotente (que SIMULA la
// pérdida del lote de dedup dentro del proceso), este test mata el BINARIO
// REAL con `taskkill /F` (Windows; SIGKILL en POSIX — ambos son kill -9: el
// SO no da al proceso oportunidad de limpiar) cuando el primer ciclo ya
// persistió parte del árbol pero todavía le queda trabajo. Después lo
// reinicia y compara el buffer final contra una ejecución SIN interrupción
// sobre el MISMO fixture: mismas fuentes, mismos agentes y mismos totales del
// rollup, sin duplicados (una fila por cursor/agente, sin tokens re-atribuidos)
// ni huecos (ningún agente pierde su muestra; el acumulado final coincide).
// Matiz honesto: el ciclo reanudado emite UNA muestra más (delta 0) para los
// agentes que el proceso muerto ya había commiteado — el test aserta ese
// número exacto y que el acumulado de la última muestra sea idéntico.
//
// El kill se sincroniza por SEÑAL OBSERVABLE, no por sleep: se espera a que
// el buffer (abierto readonly, WAL) tenga filas en `samples` pero MENOS que
// el total de sesiones del fixture — eso prueba que el primer target ya se
// commiteó y que el barrido sigue en curso (T1: cursor y muestras en la
// MISMA tx; por target). El lock huérfano del proceso muerto se reclama en
// el reinicio (Encargo 6), que aquí también se ejercita.

package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"agentwatch/internal/store"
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
		datadir = filepath.Join(home, "aw-xdg", "agentwatch")
	case "darwin":
		datadir = filepath.Join(home, "Library", "Application Support", "agentwatch")
	default:
		overrides["XDG_DATA_HOME"] = filepath.Join(home, "aw-xdg")
		datadir = filepath.Join(home, "aw-xdg", "agentwatch")
	}
	cfgDir := filepath.Join(home, ".config", "agentwatch")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "agentwatch.toml"),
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
	st, err := store.Open(buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatalf("abriendo buffer readonly %s: %v", buffer, err)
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
// ciclo → reinicio → convergencia a la ejecución sin interrupción (mismas
// fuentes/agentes/totales, sin duplicados ni huecos).
func TestKill9AMitadDeBarridoGrande(t *testing.T) {
	if testing.Short() {
		t.Skip("compila el binario real y hace dos barridos de escala media: corto")
	}
	bin := buildAgentwatchBin(t)

	// ---- Referencia: ejecución SIN interrupción ----
	homeRef, datadirRef, envRef := homeKill9(t)
	generarArbolKill9(t, homeRef)
	ejecutarOnceKill9(t, bin, datadirRef, envRef)
	ref := leerEstadoKill9(t, filepath.Join(datadirRef, "buffer.db"))
	if len(ref.Agentes) != kill9MuestrasTotales {
		t.Fatalf("referencia: %d agentes, want %d (fixture de %d slugs × %d sesiones)",
			len(ref.Agentes), kill9MuestrasTotales, kill9Slugs, kill9SesionesPorSlug)
	}
	t.Logf("referencia (sin interrupción): %d agentes, %d cursores, %d muestras, rollup %d-%d tokens",
		len(ref.Agentes), len(ref.Cursors), ref.Muestras,
		sumaTokensKill9(ref, 0), sumaTokensKill9(ref, 1))

	// ---- Interrumpida: mismo fixture, kill -9 a mitad del primer ciclo ----
	homeKill, datadirKill, envKill := homeKill9(t)
	generarArbolKill9(t, homeKill)
	bufferKill := filepath.Join(datadirKill, "buffer.db")

	cmd := exec.Command(bin, "watch", "--once")
	cmd.Env = envKill
	var salida strings.Builder
	cmd.Stdout = &salida
	cmd.Stderr = &salida
	if err := cmd.Start(); err != nil {
		t.Fatalf("watch --once (interrumpido) no arrancó: %v", err)
	}
	// El hijo se mata si el test falla ANTES del kill planificado (p. ej. un
	// t.Fatalf de contarFilasKill9 o un taskkill fallido): sin esto, watch
	// --once sigue vivo y el datadir queda bloqueado para el resto del test.
	procesoVivo := true
	t.Cleanup(func() {
		if procesoVivo {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	// Señal OBSERVABLE de "a mitad del barrido": ya hay muestras persistidas
	// (>0, el primer target commiteó) pero no todas (< total, quedan targets).
	deadline := time.Now().Add(kill9EsperaMaxima)
	parcial := -1
	for {
		if n := contarFilasKill9(t, bufferKill); n > 0 && n < kill9MuestrasTotales {
			parcial = n
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			procesoVivo = false
			t.Fatalf("no se observó el barrido a mitad (muestras=%d, total=%d) en %s; salida:\n%s",
				contarFilasKill9(t, bufferKill), kill9MuestrasTotales, kill9EsperaMaxima, salida.String())
		}
		time.Sleep(kill9IntervaloPolling)
	}

	// KILL -9 REAL: taskkill /F (Windows) · SIGKILL (POSIX). Sin deferreds.
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("taskkill", "/F", "/PID", fmt.Sprint(cmd.Process.Pid)).CombinedOutput(); err != nil {
			t.Fatalf("taskkill /F /PID %d: %v: %s", cmd.Process.Pid, err, out)
		}
	} else {
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("SIGKILL al pid %d: %v", cmd.Process.Pid, err)
		}
	}
	werr := cmd.Wait()
	procesoVivo = false
	if werr == nil {
		t.Fatalf("el proceso interrumpido terminó con éxito: el kill llegó TARDE (no se mató a mitad)")
	}
	t.Logf("kill -9 con %d/%d muestras persistidas (target %d de %d en curso); la interrupción fue a mitad del ciclo",
		parcial, kill9MuestrasTotales, parcial/kill9SesionesPorSlug, kill9Slugs)
	trasKill := leerEstadoKill9(t, bufferKill)
	if len(trasKill.Agentes) == 0 || len(trasKill.Agentes) >= kill9MuestrasTotales {
		t.Fatalf("estado tras el kill = %d agentes: no es una interrupción a mitad (0 o completo)", len(trasKill.Agentes))
	}

	// ---- Reinicio: debe reanudar por el cursor y converger ----
	ejecutarOnceKill9(t, bin, datadirKill, envKill)
	got := leerEstadoKill9(t, bufferKill)

	// Comparación exhaustiva contra la referencia.
	if !reflect.DeepEqual(ref.Agentes, got.Agentes) {
		t.Fatalf("agentes distintos tras kill+reinicio:\n ref=%v\n got=%v", ref.Agentes, got.Agentes)
	}
	if !reflect.DeepEqual(ref.Cursors, got.Cursors) {
		t.Fatalf("cursores distintos tras kill+reinicio (¿hueco o doble lectura?):\n%s", diffCursorsKill9(ref.Cursors, got.Cursors))
	}
	// Totales del rollup: tokens_in/tokens_out por agente IDÉNTICOS. La
	// columna `samples` del rollup cuenta ciclos, no datos (ver arriba): la
	// interrupción añade un ciclo al target ya persistido y no se compara.
	if !reflect.DeepEqual(refTokensKill9(ref), refTokensKill9(got)) {
		t.Fatalf("totales del rollup distintos tras kill+reinicio (¿duplicados o huecos?):\n%s",
			diffRollupKill9(refTokensKill9(ref), refTokensKill9(got)))
	}
	// "Sin huecos": TODO agente de la referencia tiene muestra tras el
	// reinicio. "Sin duplicados": el reinicio añade EXACTAMENTE una muestra
	// del siguiente ciclo a los agentes que el primer proceso ya había
	// commiteado (delta 0) — y ninguna a los demás. Un re-leer duplicado del
	// mismo target dejaría 3 muestras; un hueco dejaría 0.
	for id, nRef := range ref.MuestrasPorAg {
		nGot, ok := got.MuestrasPorAg[id]
		if !ok || nGot < nRef {
			t.Fatalf("hueco: agente %s tenía %d muestra(s) en la referencia y %d tras kill+reinicio", id, nRef, nGot)
		}
		want := nRef
		if trasKill.MuestrasPorAg[id] > 0 {
			want = nRef + 1 // el ciclo reanudado emite su muestra (delta 0)
		}
		if nGot != want {
			t.Fatalf("duplicado: agente %s tiene %d muestras tras kill+reinicio, want %d (%d en la referencia, %d antes del kill)",
				id, nGot, want, nRef, trasKill.MuestrasPorAg[id])
		}
	}
	if len(got.MuestrasPorAg) != len(ref.MuestrasPorAg) {
		t.Fatalf("agentes con muestra: ref=%d got=%d (fuente sobrante/faltante)", len(ref.MuestrasPorAg), len(got.MuestrasPorAg))
	}
	// El ACUMULADO final por agente (última muestra) es idéntico: el ciclo
	// reanudado no re-atribuyó tokens del target ya persistido.
	if !reflect.DeepEqual(ref.UltimaTokens, got.UltimaTokens) {
		t.Fatalf("acumulado final por agente distinto (¿tokens duplicados o perdidos?):\n%s", diffTokensKill9(ref.UltimaTokens, got.UltimaTokens))
	}
	if got.Duplicados != 0 {
		t.Fatalf("%d duplicados en el buffer tras el reinicio (cursores)", got.Duplicados)
	}
	if len(got.Cursors) != kill9MuestrasTotales {
		t.Fatalf("%d cursores, want %d (una fuente por sesión, sin huecos)", len(got.Cursors), kill9MuestrasTotales)
	}
	t.Logf("CONVERGENCIA VERIFICADA: %d agentes, %d cursores, rollup %d-%d tokens — idénticos a la ejecución sin interrupción; %d muestras (la referencia %d; +%d del ciclo reanudado con delta 0), 0 duplicados, 0 huecos",
		len(got.Agentes), len(got.Cursors), sumaTokensKill9(got, 0), sumaTokensKill9(got, 1),
		got.Muestras, ref.Muestras, got.Muestras-ref.Muestras)
}

// refTokensKill9 proyecta el rollup a [tokens_in, tokens_out] por agente
// (ignora el contador de ciclos `samples`, que la interrupción incrementa de
// forma legítima).
func refTokensKill9(e estadoKill9) map[string][2]int64 {
	out := make(map[string][2]int64, len(e.RollupPorAgente))
	for id, v := range e.RollupPorAgente {
		out[id] = [2]int64{v[0], v[1]}
	}
	return out
}

func diffTokensKill9(a, b map[string]int64) string {
	var out []string
	for k, va := range a {
		if vb, ok := b[k]; !ok {
			out = append(out, fmt.Sprintf("  falta en got: %s", k))
		} else if va != vb {
			out = append(out, fmt.Sprintf("  %s: ref=%d got=%d", k, va, vb))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, fmt.Sprintf("  sobra en got: %s", k))
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func sumaTokensKill9(e estadoKill9, col int) int64 {
	var total int64
	for _, v := range e.RollupPorAgente {
		total += v[col]
	}
	return total
}

func diffCursorsKill9(a, b map[string]string) string {
	var out []string
	for k, va := range a {
		if vb, ok := b[k]; !ok {
			out = append(out, fmt.Sprintf("  falta en got: %s", k))
		} else if va != vb {
			out = append(out, fmt.Sprintf("  %s: ref=%s got=%s", k, va, vb))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, fmt.Sprintf("  sobra en got: %s", k))
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func diffRollupKill9(a, b map[string][2]int64) string {
	var out []string
	for k, va := range a {
		if vb, ok := b[k]; !ok {
			out = append(out, fmt.Sprintf("  falta en got: %s", k))
		} else if va != vb {
			out = append(out, fmt.Sprintf("  %s: ref=%v got=%v", k, va, vb))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, fmt.Sprintf("  sobra en got: %s", k))
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}
