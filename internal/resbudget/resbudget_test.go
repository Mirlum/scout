package resbudget

// TestResourceBudget (§9.4, R9, §12 paso 6): presupuesto de recursos como
// test automático en las tres plataformas, medido sobre el BINARIO REAL
// `scout` como subproceso (el presupuesto del diseño es del daemon,
// §1.1.5 — el binario de test que lo invoca NO es la carga medida).
//
//   - Línea base del MISMO runner (R9): el binario real corre sobre
//     (a) árbol VACÍO — referencia literal del §9.4, registro en el log de CI;
//     (b) árbol MINIMAL (1×1×2) — suelo del binario + CPU de reposo base;
//     (c) árbol a MEDIA ESCALA — base del margen relativo de RSS: duplicar
//     la carga (full vs half) no debe más que ×margen el pico, que es el
//     detector de regresiones de escalado que el margen protege (R9). Una
//     base a árbol vacío/minimal es estructuralmente más débil que cualquier
//     carga real: el ratio contra ella mediría el coste del trabajo, no una
//     regresión (R9 en espejo).
//   - Escenarios (generador §9.4: 50 proyectos × 20 sesiones × 2000 líneas
//     JSONL = 1000 sesiones):
//     A) `watch --once` sobre el árbol grande → RSS pico (dual) + duración.
//     B) tormenta de eventos con el debounce P4 activo → CPU (ventana real
//        de Times) ≤ base + margen aditivo y < cap 2 % (R9).
//     C) reposo (daemon vivo, sin eventos, régimen permanente tras settle) →
//        CPU ≤ base + margen y < cap 1 %; sin fuga: delta RSS < 5 MB.
//     D) corrida larga con N ciclos de reconciliación → RSS estable
//        (delta < 5 MB, tendencia no creciente) y pico bajo los caps.
//   - Aserción DUAL (R9): margen relativo (primario) + capes absolutos de
//     red de seguridad. DOS capes de RSS con nombre distinto (T4): el
//     residente 50 MB (`resbudget.rss_max_mb`, INTACTO) para reposo/
//     tormenta/ciclos y el pico global, y el PROPIO del one-shot en frío
//     46 MB (`resbudget.rss_once_max_mb`, fijado con el pico medido 42.7 MB
//     a escala completa + ~7 %) para el escenario A. CPU < 1 % reposo /
//     < 2 % tormenta. Capes/márgenes en config (resbudget.*) pisables por
//     env; NADA hardcoded aquí.
//   - TestEscaladoPicoAcotado (T5): el pico one-shot 1/10 → 1/5 crece de
//     forma ACOTADA (medido con datadir limpio: 22.7 → 29.1–30.0 MB, delta
//     +6.3–7.6 MB; margen fijo 10 MB; el valor anterior 8 MB se fijó con
//     cursores persistidos, que ocultaban el escaneo).
//
// Duraciones: defaults CI-friendly (las ventanas 60/120 s de §9.4 se activan
// con SCOUT_RESBUDGET_FULL=1; ajustables por env).

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

// ventanasCPUN: number of consecutive windows in which a scenario's CPU is
// measured; the verdict uses the MEDIAN of their averages (a periodic
// daemon tick lands in one window only — see cpuMediana).
const ventanasCPUN = 5

// TestMain enruta el modo storm-writer (escritor de tormenta en subproceso
// separado: su coste NO es parte del presupuesto — es el generador de carga).
func TestMain(m *testing.M) {
	switch os.Getenv("SCOUT_RESBUDGET_MODE") {
	case "storm-writer":
		os.Exit(runStormWriterMode())
	}
	os.Exit(m.Run())
}

// ---------------------------------------------------------------------------
// modo storm-writer (append de 1 byte rotando por los .jsonl — línea truncada
// que el parser re-parsea, R13d).

func runStormWriterMode() int {
	root := os.Getenv("SCOUT_RESBUDGET_STORM_DIR")
	secs := durEnv("SCOUT_RESBUDGET_STORM", 15*time.Second)
	rate := durEnv("SCOUT_RESBUDGET_STORM_RATE", 20*time.Millisecond)
	if root == "" {
		return 2
	}
	var files []string
	slugDirs, err := os.ReadDir(root)
	if err != nil {
		return 1
	}
	for _, sd := range slugDirs {
		if !sd.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, sd.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				files = append(files, filepath.Join(root, sd.Name(), e.Name()))
			}
		}
	}
	if len(files) == 0 {
		return 0
	}
	deadline := time.Now().Add(secs)
	for i := 0; time.Now().Before(deadline); i++ {
		fh, err := os.OpenFile(files[i%len(files)], os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fh.Write([]byte{'x'})
			fh.Close()
		}
		time.Sleep(rate)
	}
	return 0
}

// ---------------------------------------------------------------------------
// helpers

func durEnv(name string, def time.Duration) time.Duration {
	if raw := strings.TrimSpace(os.Getenv(name)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func intEnv(name string, def int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	if n <= 0 {
		return def
	}
	return n
}

// runDirs resuelve home + datadir de UNA corrida del binario real siguiendo
// las MISMAS reglas de paths (§1.1): Windows → LOCALAPPDATA\scout;
// POSIX → XDG_DATA_HOME/scout; macOS → HOME/Library/Application
// Support. Todo bajo el home sintético (principio 1: nada fuera del tmp).
func runDirs(t *testing.T) (home, datadir string, ps paths.PathSet) {
	t.Helper()
	home = t.TempDir()
	switch runtime.GOOS {
	case "windows":
		datadir = filepath.Join(home, "aw-xdg", "scout") // LOCALAPPDATA=home\aw-xdg
	case "darwin":
		datadir = filepath.Join(home, "Library", "Application Support", "scout") // HOME
	default:
		datadir = filepath.Join(home, "aw-xdg", "scout") // XDG_DATA_HOME=home\aw-xdg
	}
	ps = paths.PathSet{
		Datadir:    datadir,
		ConfigDir:  filepath.Join(home, ".config", "scout"), // D8 (todas las OS)
		Buffer:     filepath.Join(datadir, "buffer.db"),
		HashKey:    filepath.Join(datadir, "hash.key"),
		DaemonLock: filepath.Join(datadir, "daemon.lock"),
		ManifestsD: filepath.Join(home, ".config", "scout", "manifests.d"),
	}
	return home, datadir, ps
}

// envFiltered construye el env del subproceso: los overrides GANAN y la clave
// previa se elimina (claves duplicadas son indefinidas en Windows).
func envFiltered(overrides map[string]string) []string {
	out := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, dup := overrides[key]; dup {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// childEnv resuelve el env del binario real para un home sintético: los
// harnesses ven ~ y el datadir de scout cae bajo el tmp (runDirs es su
// espejo exacto).
func childEnv(home string) map[string]string {
	env := map[string]string{
		"HOME":        home,
		"USERPROFILE": home,
		"CGO_ENABLED": "0",
	}
	switch runtime.GOOS {
	case "windows":
		env["LOCALAPPDATA"] = filepath.Join(home, "aw-xdg") // datadir = ...\scout
	case "darwin":
		// datadir por HOME: nada extra (runDirs lo replica).
	default:
		env["XDG_DATA_HOME"] = filepath.Join(home, "aw-xdg")
	}
	return env
}

// writeTestConfig writes the test config: watcher reconciliation ENABLED
// with a LONG interval (10 min), log at error level, P4 debounce with its
// default.
//
// WHY reconciliation enabled: the watcher only watches a project dir
// (slug) when it PROMOTES it (hot set, R11). With the reconciliation off,
// the slug dirs were NEVER promoted → the storm events did NOT reach the
// daemon → scenario B measured the daemon's background noise (a WAL
// checkpoint that landed in the window), NOT a storm: the storm coverage
// of the budget was EMPTY. With the reconciliation enabled (as in
// production) the promotion happens in the initial reconcile and the
// storm really arrives.
//
// The 10 min interval keeps the measurement windows clean: the initial
// reconcile (the one that promotes) happens at startup, and the periodic
// one does not land inside the 15 s windows.
func writeTestConfig(t *testing.T, home string) {
	t.Helper()
	cfgDir := filepath.Join(home, ".config", "scout")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	toml := "[watcher]\nreconcile_enabled = true\nreconcile_interval = \"10m\"\n[log]\nlevel = \"error\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "scout.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeCyclesConfig escribe la config del escenario D: reconciliación CORTA
// (N ciclos reales del ciclo residente, §6.1) vía --config.
func writeCyclesConfig(t *testing.T, path string, interval time.Duration) {
	t.Helper()
	toml := fmt.Sprintf("[watcher]\nreconcile_enabled = true\nreconcile_interval = %q\n[log]\nlevel = \"error\"\n", interval.String())
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

// buildBinario compila el binario REAL (CGO_ENABLED=0, §8.3) y devuelve su
// ruta. En CI el cache de build del paso previo lo hace instantáneo.
func buildBinario(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "scout")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, goTool(), "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/scout")
	// El cwd del test binario es el dir del paquete: el build corre en la
	// raíz del módulo (./cmd/scout es una ruta del repo).
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = envFiltered(map[string]string{"CGO_ENABLED": "0"})
	if outb, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compilando el binario real: %v\n%s", err, outb)
	}
	return out
}

func goTool() string {
	if raw := strings.TrimSpace(os.Getenv("SCOUT_GO")); raw != "" {
		return raw
	}
	return "go"
}

// generarArbolClaudeCode escribe el árbol sintético del §9.4 bajo
// <home>/.claude/projects (layout claude-code: <slug>/<uuid>.jsonl). Nombres
// de archivo uuid canónicos (filtro H6d del parser). Devuelve bytes totales.
func generarArbolClaudeCode(t *testing.T, home string, slugs, sesionesPorSlug, lineas int) int64 {
	t.Helper()
	root := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	var total int64
	for s := 0; s < slugs; s++ {
		slug := fmt.Sprintf("-Users-dev-proyecto-%02d", s)
		dir := filepath.Join(root, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < sesionesPorSlug; j++ {
			n := s*sesionesPorSlug + j
			uuid := fmt.Sprintf("%08x-0000-4000-8000-%012x", n+1, n+1)
			cwd := fmt.Sprintf("C:/Users/dev/proyecto-%02d", s)
			var buf bytes.Buffer
			for k := 0; k < lineas; k++ {
				ts := fmt.Sprintf("2026-12-04T%02d:%02d:%02d.000Z", (k/3600)%24, (k/60)%60, k%60)
				if k%2 == 0 { // turno: assistant (usage con message.id, H1/H3)
					fmt.Fprintf(&buf, `{"type":"assistant","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"assistant","model":"claude-sonnet-4-5","id":"msg-%08x-%06d",`+
						`"content":[{"type":"text","text":"turno %06d"}],`+
						`"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`+"\n",
						uuid, cwd, ts, n+1, k, k, 1000+(k%900), 100+(k%300), 50+(k%40), 10+(k%20))
				} else { // user entre turnos
					fmt.Fprintf(&buf, `{"type":"user","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"user","content":"prompt %06d"}}`+"\n",
						uuid, cwd, ts, k)
				}
			}
			f := filepath.Join(dir, uuid+".jsonl")
			if err := os.WriteFile(f, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			total += int64(buf.Len())
		}
	}
	return total
}

// runOnceChild corre `<bin> watch --once` y mide (wall, RSS pico, CPU prom de
// toda la vida del hijo — para un one-shot la vida ES la ventana).
func runOnceChild(t *testing.T, bin, home string, timeout time.Duration) (time.Duration, float64, float64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "watch", "--once")
	cmd.Env = envFiltered(childEnv(home))
	var salida bytes.Buffer
	cmd.Stdout = &salida
	cmd.Stderr = &salida
	t0 := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatalf("watch --once no arrancó: %v", err)
	}
	child, err := NewChildSampler(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("sampler del hijo: %v", err)
	}
	child.Start(50 * time.Millisecond)
	werr := cmd.Wait()
	child.Stop()
	if werr != nil {
		t.Fatalf("watch --once falló: %v\nsalida:\n%s", werr, salida.String())
	}
	return time.Since(t0), child.PeakRSSMB(), child.CPUAverage()
}

// bufferSamples cuenta las muestras del buffer (readonly: jamás toca al
// daemon, D5).
func bufferSamples(ps paths.PathSet) int {
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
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

// esperarMuestras espera hasta que el buffer tenga ≥ n muestras (primer ciclo
// del residente) o falla por timeout. `salida` se evalúa AL CONSTRUIR el
// error: string() antes de esperar dejaría el mensaje con la salida vacía.
func esperarMuestras(t *testing.T, ps paths.PathSet, n int, timeout time.Duration, salida func() string) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := -1
	for {
		last = bufferSamples(ps)
		if last >= n {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("buffer sin %d muestras tras %s (último: %d)\nsalida del daemon:\n%s", n, timeout, last, salida())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// residente es un daemon `watch` vivo medido por ChildSampler.
type residente struct {
	cmd     *exec.Cmd
	sampler *ChildSampler
	salida  *bytes.Buffer
}

// esperarQuieto waits until the buffer stops growing: the daemon finished
// its startup work (first cycle + the watcher promotion flush after the
// initial reconcile). Without this wait, that work lands inside the idle
// window and pollutes the baseline with work that is NOT idle.
func esperarQuieto(t *testing.T, ps paths.PathSet, quieto time.Duration) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	ultimo := bufferSamples(ps)
	estable := time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		n := bufferSamples(ps)
		if n != ultimo {
			ultimo = n
			estable = time.Now()
			continue
		}
		if time.Since(estable) >= quieto {
			return
		}
	}
	t.Fatalf("the daemon did not settle within 2 min (samples=%d): the startup work pollutes the window", ultimo)
}

// cpuMediana measures the child's CPU over N consecutive windows and
// returns the MEDIAN of their averages (every window stays in the log for
// audit).
//
// WHY the median and not the average: the daemon has periodic ticks (the
// WAL checkpoint every 60 s) whose cost lands in ONE window; the average
// charged that spike to the whole window and the verdict depended on
// whether the tick landed inside or outside it (the measured value jumped
// between 0.00 % and 2.40 % for the SAME code — the test was bimodal, not
// the daemon noisy). The median of 5 windows discards the outlier: the
// verdict measures the SCENARIO (idle / storm), not a tick.
func cpuMediana(t *testing.T, s *ChildSampler, ventana time.Duration, n int) (float64, []float64) {
	t.Helper()
	medidas := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		mark, err := s.CPUMark()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(ventana)
		avg, err := s.CPUWindowAvg(mark)
		if err != nil {
			t.Fatal(err)
		}
		medidas = append(medidas, avg)
	}
	orden := append([]float64(nil), medidas...)
	sort.Float64s(orden)
	return orden[len(orden)/2], medidas
}

// arrancarResidente starts the real daemon (`<bin> watch`, resident mode;
// configExtra is an optional --config path) and waits for its first cycle.
// It registers the cleanup: if the test dies, the child does not stay alive
// holding the buffer/binary.
func arrancarResidente(t *testing.T, bin, home string, ps paths.PathSet, sesiones int, configExtra string) *residente {
	t.Helper()
	args := []string{"watch"}
	if configExtra != "" {
		args = append(args, "--config", configExtra)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = envFiltered(childEnv(home))
	salida := &bytes.Buffer{}
	cmd.Stdout = salida
	cmd.Stderr = salida
	if err := cmd.Start(); err != nil {
		t.Fatalf("watch no arrancó: %v", err)
	}
	child, err := NewChildSampler(cmd.Process.Pid)
	if err != nil {
		cmd.Process.Kill()
		t.Fatalf("sampler del residente: %v", err)
	}
	child.Start(50 * time.Millisecond)
	r := &residente{cmd: cmd, sampler: child, salida: salida}
	t.Cleanup(func() { r.detener() })
	// El primer ciclo escanea el árbol entero: esperar TODAS las muestras.
	esperarMuestras(t, ps, sesiones, 3*time.Minute, salida.String)
	return r
}

// detener mata el residente y devuelve (cpu promedio de toda la vida, salida).
func (r *residente) detener() (float64, string) {
	cpu := r.sampler.CPUAverage()
	r.sampler.Stop()
	_ = r.cmd.Process.Kill()
	_ = r.cmd.Wait()
	return cpu, r.salida.String()
}

// assertDual registra/falla una aserción DUAL (§9.4, R9) con salida accionable.
func assertDual(t *testing.T, a Assertion) {
	t.Helper()
	if a.Violated() {
		for _, line := range a.Violations() {
			t.Error(line)
		}
		return
	}
	if lines := a.Violations(); len(lines) > 0 {
		t.Log(lines[0])
	}
}

// baseDelRunner es la línea base del MISMO binario real en el MISMO runner.
type baseDelRunner struct {
	RSSPeakMB  float64 // one-shot sobre árbol minimal (suelo del binario)
	CPUIdlePct float64 // residente minimal en reposo (régimen permanente)
}

// medirBase corre la línea base del binario real sobre el MISMO runner:
//   - árbol VACÍO — referencia literal del §9.4, solo registro en el log;
//   - árbol MINIMAL (1×1×2) one-shot ×2 — suelo del binario;
//   - árbol MINIMAL residente — CPU de reposo base (régimen permanente);
//   - árbol a MEDIA ESCALA one-shot ×2 — base del margen relativo de RSS:
//     duplicar la carga (full vs half) no debe más que ×margen el pico — el
//     detector de regresiones de ESCALADO que el margen protege (R9). Una
//     base a árbol vacío/minimal es estructuralmente más débil que cualquier
//     carga real: el ratio contra ella mediría el coste del trabajo, no una
//     regresión.
func medirBase(t *testing.T, bin string, idle time.Duration, slugs, lineas int) (baseDelRunner, float64) {
	t.Helper()

	// (a) VACÍO (referencia §9.4).
	emptyHome, _, _ := runDirs(t)
	writeTestConfig(t, emptyHome)
	_, rssEmpty, _ := runOnceChild(t, bin, emptyHome, 2*time.Minute)
	t.Logf("referencia §9.4 (árbol VACÍO, sin harnesses): rss_peak=%.1f MB — registro de CI (R9)", rssEmpty)

	// (b)+(c) MINIMAL: suelo del binario + CPU de reposo base.
	minHome, _, psMin := runDirs(t)
	writeTestConfig(t, minHome)
	generarArbolClaudeCode(t, minHome, 1, 1, 2)
	rssMin := 0.0
	for i := 0; i < 2; i++ { // ×2: pico robusto (el working set es ruidoso)
		_, peak, _ := runOnceChild(t, bin, minHome, 2*time.Minute)
		rssMin = max(rssMin, peak)
	}
	res := arrancarResidente(t, bin, minHome, psMin, 1, "")
	// The daemon finishes its startup work (cycle + promotion flush): wait
	// until the buffer settles before measuring the idle CPU.
	esperarQuieto(t, psMin, 2*time.Second)
	time.Sleep(2 * time.Second) // settle: régimen permanente, no el arranque
	cpuIdle, _ := cpuMediana(t, res.sampler, idle/ventanasCPUN, ventanasCPUN)
	res.detener()

	// (d) MEDIA ESCALA: base del margen relativo de RSS (½ del árbol grande).
	halfHome, _, _ := runDirs(t)
	writeTestConfig(t, halfHome)
	generarArbolClaudeCode(t, halfHome, slugs/2, 20, lineas)
	rssHalf := 0.0
	for i := 0; i < 2; i++ {
		_, peak, _ := runOnceChild(t, bin, halfHome, 10*time.Minute)
		rssHalf = max(rssHalf, peak)
	}
	t.Logf("bases del runner: minimal=%.1f MB (vacío %.1f MB), media-escala=%.1f MB, cpu_idle=%.2f%%",
		rssMin, rssEmpty, rssHalf, cpuIdle)

	return baseDelRunner{RSSPeakMB: rssMin, CPUIdlePct: cpuIdle}, rssHalf
}

// ---------------------------------------------------------------------------
// EL TEST

func TestResourceBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("presupuesto de recursos omitido en -short (medición en tiempo real)")
	}

	// Caps/márgenes: config del diseño + overrides de env (§9.4/R9).
	rb := config.Defaults().Resbudget
	caps, envAplicada := CapsFromEnv(Caps{
		RSSMaxMB:           rb.RSSMaxMB,
		RSSOnceMaxMB:       rb.RSSOnceMaxMB,
		CPUIdlePercent:     rb.CPUIdlePercent,
		CPUStormPercent:    rb.CPUStormPercent,
		RSSMargin:          rb.RSSMargin,
		CPUMarginPoints:    rb.CPUMarginPoints,
		CPUBaseWeakPercent: 0.05, // R9: base de CPU < 0.05 % → relativo no significativo
	})
	if len(envAplicada) > 0 {
		t.Logf("caps con override de env: %v", envAplicada)
	}

	// Duraciones (defaults CI-friendly; §9.4 completo: FULL=1 → 60/120 s).
	idleDur := durEnv("SCOUT_RESBUDGET_IDLE", 15*time.Second)
	stormDur := durEnv("SCOUT_RESBUDGET_STORM", 15*time.Second)
	// N ventanas del escenario D. DEFAULT 3: la PRIMERA ventana se DESCARTA
	// del delta (ver escenario D: con el residente arrancando mide el
	// arranque, no el estado estacionario); quedan ≥2 ventanas comparables.
	// Auditoría más larga con SCOUT_RESBUDGET_CYCLES=10. (El ratchet del
	// working set de Windows ~1.8 MB/ciclo que motivaba un default bajo era
	// el pico del Save con marshalIndent + los buckets históricos del estado
	// de dedup: corregidos en v1.5 — Save en streaming + rebuild de mapas
	// tras consolidación.)
	ciclos := intEnv("SCOUT_RESBUDGET_CYCLES", 3)
	onceLimit := durEnv("SCOUT_RESBUDGET_ONCE_LIMIT", 5*time.Minute)
	// CPU measurement windows: each scenario is split into consecutive
	// windows and the MEDIAN of their averages is taken (a periodic daemon
	// tick —e.g. the WAL checkpoint— lands in one window only and must not
	// decide the verdict; see cpuMediana).
	ventanaCPU := idleDur / ventanasCPUN
	ventanaStorm := stormDur / ventanasCPUN
	if os.Getenv("SCOUT_RESBUDGET_FULL") != "" {
		idleDur, stormDur = 60*time.Second, 120*time.Second
	}

	// Binario REAL + generador §9.4 (50 proyectos × 20 sesiones × 2000 líneas
	// = 1000 sesiones, ~594 MB). ESCALA POR DEFECTO DEL TEST: 1/10 (100
	// sesiones, corridas locales rápidas). La CI corre la ESCALA COMPLETA
	// del diseño (SCOUT_RESBUDGET_SCALE=1/1 en ci.yml): con la
	// optimización del estado de dedup H1 (v1.5: Save en streaming + cap
	// global a escala Store + rebuild de mapas — ver README) el presupuesto
	// RSS < 50 MB SÍ se sostiene a escala completa (medido 40.1 MB en v1.5;
	// re-medido 42.6–43.1 MB el 8-dic-2026 en 3 corridas, escalado
	// acotado/sublineal (1/10 → 1/5: +6.3–7.6 MB; el one-shot tiene además
	// su cap propio de 46 MB, T4).
	// Aserción DUAL intacta (R9): margen relativo ×1.25 + cap absoluto.
	const designSlugs, designLineas = 50, 2000
	slugs, lineas := designSlugs/10, designLineas/10
	if scale := strings.TrimSpace(os.Getenv("SCOUT_RESBUDGET_SCALE")); scale != "" {
		var num, den int
		if _, err := fmt.Sscanf(scale, "%d/%d", &num, &den); err == nil && num > 0 && den > 0 {
			slugs, lineas = designSlugs*num/den, designLineas*num/den
			slugs, lineas = max(slugs, 2), max(lineas, 4)
		}
	}
	bin := buildBinario(t)
	home, _, ps := runDirs(t)
	writeTestConfig(t, home)
	const sesionesPorSlug = 20
	treeBytes := generarArbolClaudeCode(t, home, slugs, sesionesPorSlug, lineas)
	sesionesTotal := slugs * sesionesPorSlug
	t.Logf("árbol sintético: %d slugs × %d sesiones × %d líneas = %d sesiones, %.1f MB (§9.4)",
		slugs, sesionesPorSlug, lineas, sesionesTotal, float64(treeBytes)/(1<<20))

	// Línea base del MISMO runner (binario real, subproceso) — R9.
	base, rssHalfBase := medirBase(t, bin, min(idleDur, 4*time.Second), slugs, lineas)
	t.Logf("LÍNEA BASE mismo runner (R9, registro de CI): minimal=%.1f MB, media-escala=%.1f MB, cpu_idle=%.2f%%, plataforma=%s",
		base.RSSPeakMB, rssHalfBase, base.CPUIdlePct, PlatformString())
	if base.RSSPeakMB <= 0 || rssHalfBase <= 0 {
		t.Fatalf("línea base inválida (minimal=%.1f, media=%.1f): el medidor no funciona en %s",
			base.RSSPeakMB, rssHalfBase, PlatformString())
	}
	// R9: el chequeo RELATIVO de RSS solo aplica cuando la base NO está
	// dominada por el suelo del binario — regla DETERMINISTA (base < 3 ×
	// suelo): a escala CI el árbol de media escala queda pegado al suelo del
	// binario (18-24 MB contra 9-12 MB) y el ratio mediría el coste del
	// trabajo, no una regresión; a la escala del generador §9.4 la base
	// (≈379 MB ≫ 3 × suelo) SÍ activa el relativo. El cap absoluto cubre el
	// caso débil SIEMPRE, y los números quedan en el log de CI para
	// comparabilidad entre runs (R9).
	rssWeak := rssHalfBase < 3*base.RSSPeakMB

	globalPeak := 0.0

	// ---- Escenario A: `watch --once` sobre el árbol grande (§9.4.1) ----
	// ×2 corridas: el pico del working set es ruidoso (GC de Go); el máximo
	// de dos es el pico real (conservador).
	t0 := time.Now()
	peakA := 0.0
	for i := 0; i < 2; i++ {
		_, peak, _ := runOnceChild(t, bin, home, onceLimit)
		peakA = max(peakA, peak)
	}
	durA := time.Since(t0) / 2
	globalPeak = max(globalPeak, peakA)
	t.Logf("A one-shot árbol grande: %s/corrida, rss_peak=%.1f MB (cap one-shot %.0f MB; base media-escala %.1f MB)",
		durA, peakA, caps.RSSOnceMaxMB, rssHalfBase)
	// T4: el one-shot en frío aserta contra SU cap (medido a escala completa +
	// ~7 % de margen). El residente de 50 MB queda para reposo/tormenta/
	// ciclos y el pico global; la aserción DUAL (margen + cap) sigue intacta.
	assertDual(t, Assertion{
		Scenario: "escenario A: one-shot sobre árbol grande", Metric: "rss_peak_mb", Unit: "MB",
		Measured: peakA, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSOnceMaxMB, BaseWeak: rssWeak,
	})

	// ---- Residente para reposo (C) y tormenta (B) ----
	res := arrancarResidente(t, bin, home, ps, sesionesTotal, "")
	// The daemon finishes its startup work (first cycle + the watcher
	// promotion flush after the initial reconcile): wait until the buffer
	// settles BEFORE measuring the idle window — otherwise that work lands
	// inside the idle window and pollutes the baseline.
	esperarQuieto(t, ps, 2*time.Second)

	// ---- Escenario C: reposo (§9.4.3): sin eventos → CPU casi nula, RSS estable ----
	// Ventana REAL de CPU (Times dentro de la ventana, tras settle): el
	// primer ciclo es trabajo real y no se le atribuye al reposo. The
	// duration is split into consecutive windows and the MEDIAN of their
	// averages is taken (a periodic tick lands in one window only).
	time.Sleep(3 * time.Second) // settle: régimen permanente
	rssIdle0, err := res.sampler.RSSMB()
	if err != nil {
		t.Fatal(err)
	}
	avgIdle, ventanasIdle := cpuMediana(t, res.sampler, ventanaCPU, ventanasCPUN)
	rssIdle1, err := res.sampler.RSSMB()
	if err != nil {
		t.Fatal(err)
	}
	peakIdle := res.sampler.PeakRSSMB()
	globalPeak = max(globalPeak, peakIdle)
	deltaIdle := rssIdle1 - rssIdle0
	t.Logf("C reposo %s: cpu=%.2f%% (median of %d windows of %s: %v, base %.2f%%), rss %.1f → %.1f MB (delta %.2f MB)",
		idleDur, avgIdle, ventanasCPUN, ventanaCPU, ventanasIdle, base.CPUIdlePct, rssIdle0, rssIdle1, deltaIdle)
	assertDual(t, Assertion{
		Scenario: "escenario C: reposo sin eventos", Metric: "cpu_avg_percent", Unit: "%",
		Measured: avgIdle, Base: base.CPUIdlePct, MarginPoints: caps.CPUMarginPoints,
		Cap: caps.CPUIdlePercent, BaseWeak: base.CPUIdlePct < caps.CPUBaseWeakPercent,
	})
	if deltaIdle > 5 {
		t.Errorf("escenario C: RSS creció %.2f MB en %s de reposo (> 5 MB: fuga en el loop de eventos, §9.4.3)", deltaIdle, idleDur)
	}

	// ---- Escenario B: tormenta de eventos con debounce P4 activo (§9.4.2) ----
	// El escritor corre en SU PROPIO subproceso (generador de carga, no
	// presupuesto); el ChildSampler mide SOLO al daemon, and the CPU is the
	// MEDIAN of the storm windows (not the resident's whole life).
	//
	// The writer runs IN PARALLEL with the measurement: if it finished
	// first, the last window would measure idle and the median would hide
	// it.
	writerCtx, writerCancel := context.WithTimeout(context.Background(), stormDur+time.Minute)
	defer writerCancel()
	writer := exec.CommandContext(writerCtx, os.Args[0])
	writer.Env = envFiltered(map[string]string{
		"SCOUT_RESBUDGET_MODE":      "storm-writer",
		"SCOUT_RESBUDGET_STORM_DIR": filepath.Join(home, ".claude", "projects"),
		// + one window: the storm covers EVERY measured window.
		"SCOUT_RESBUDGET_STORM": (stormDur + ventanaStorm).String(),
	})
	var writerOut bytes.Buffer
	writer.Stdout = &writerOut
	writer.Stderr = &writerOut
	if err := writer.Start(); err != nil {
		t.Fatalf("escritor de tormenta: %v", err)
	}
	avgStorm, ventanasStorm := cpuMediana(t, res.sampler, ventanaStorm, ventanasCPUN)
	if werr := writer.Wait(); werr != nil {
		t.Fatalf("escritor de tormenta: %v\n%s", werr, writerOut.String())
	}
	peakStorm := res.sampler.PeakRSSMB()
	globalPeak = max(globalPeak, peakStorm)
	t.Logf("B tormenta %s: cpu=%.2f%% (median of %d windows of %s: %v, cap %.1f%%, idle base of the same daemon %.2f%%), rss_peak=%.1f MB",
		stormDur, avgStorm, ventanasCPUN, ventanaStorm, ventanasStorm, caps.CPUStormPercent, avgIdle, peakStorm)
	assertDual(t, Assertion{
		Scenario: "escenario B: tormenta de eventos (debounce P4)", Metric: "cpu_avg_percent", Unit: "%",
		Measured: avgStorm, Base: avgIdle, MarginPoints: caps.CPUMarginPoints,
		Cap: caps.CPUStormPercent, BaseWeak: avgIdle < caps.CPUBaseWeakPercent,
	})
	assertDual(t, Assertion{
		Scenario: "escenario B: tormenta de eventos", Metric: "rss_peak_mb", Unit: "MB",
		Measured: peakStorm, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSMaxMB, BaseWeak: rssWeak,
	})

	res.detener()

	// ---- Escenario D: corrida larga con N ciclos (memoria estable, §9.4) ----
	// Residente con reconciliación corta (config via --config): cada tick
	// corre UN ciclo del pipeline (§6.1: una muestra por sesión por ciclo) —
	// la RSS se muestrea cada 500 ms durante los N ciclos.
	cyclesCfg := filepath.Join(t.TempDir(), "cycles.toml")
	writeCyclesConfig(t, cyclesCfg, 2*time.Second)
	// El residente D reutiliza el buffer de los escenarios A/B/C: el conteo
	// ABSOLUTO de arrancarResidente ya se cumple y NO esperaría su primer
	// ciclo (el muestreo empezaría en el arranque). Anclar en el conteo
	// previo y esperar `sesionesTotal` muestras NUEVAS = primer ciclo D
	// completo antes de muestrear.
	baseD := bufferSamples(ps)
	if baseD < 0 {
		t.Fatal("no se pudo leer el buffer antes del escenario D")
	}
	resD := arrancarResidente(t, bin, home, ps, sesionesTotal, cyclesCfg)
	// Deadline del PRIMER ciclo D a escala 1/1: el barrido inicial relee el
	// árbol completo (594 MB) en un runner lento y compite con la base del
	// runner; 3 min era justo (flake potencial). 8 min deja margen sin tapar
	// un cuelgue real: el fallo sigue siendo explícito con la salida real.
	esperarMuestras(t, ps, baseD+sesionesTotal, 8*time.Minute, resD.salida.String)
	// Muestreo cada 250 ms: por VENTANA se toma el MÍNIMO de RSS — el mínimo
	// filtra el ratchet del working set (cada ciclo toca su pico de
	// DedupStateStore.Save — corregido v1.5: Save en streaming —) y deja
	// pasar SOLO una fuga real (el suelo del working set sube ventana a
	// ventana). La PRIMERA ventana se DESCARTA: mide el transitorio del
	// arranque/fin del primer ciclo (12–20 MB) contra la rampa del escaneo
	// (hasta 28 MB) y era el rojo intermitente a escala 1/1; el delta se
	// calcula entre las ventanas 2..N, ya en régimen estacionario.
	const muestrasPorCiclo = 8
	var minPorCiclo []float64
	curMin := 1e9
	for i := 0; i < ciclos*muestrasPorCiclo; i++ {
		time.Sleep(250 * time.Millisecond)
		if rss, rerr := resD.sampler.RSSMB(); rerr == nil && rss > 0 {
			curMin = min(curMin, rss)
		}
		if (i+1)%muestrasPorCiclo == 0 {
			minPorCiclo = append(minPorCiclo, curMin)
			curMin = 1e9
		}
	}
	peakD := resD.sampler.PeakRSSMB()
	globalPeak = max(globalPeak, peakD)
	cpuD, salidaD := resD.detener()
	if salidaD != "" {
		t.Logf("D salida del binario (m8): %s", salidaD)
	}
	// Auditoría: TODAS las ventanas medidas (incluida la descartada) van al
	// log de CI — sin esto el descarte de la primera no es auditable.
	t.Logf("ventanas medidas: %v", minPorCiclo)
	ventanas := minPorCiclo
	if len(ventanas) > 1 {
		ventanas = ventanas[1:] // descartar el arranque (ver arriba)
	}
	if len(ventanas) < 2 {
		t.Fatalf("escenario D: %d ventana(s) medidas (%v) — tras descartar la primera hacen falta ≥2 para medir un delta real; con SCOUT_RESBUDGET_CYCLES=2 el delta sería 0.00 y el gate pasaría en vacío. Sube CYCLES (≥3) o el intervalo de reconciliación",
			len(minPorCiclo), minPorCiclo)
	}
	fMin, lMin := ventanas[0], ventanas[len(ventanas)-1]
	deltaMin := lMin - fMin
	t.Logf("D corrida larga: %d ventanas medidas, %d comparadas (primera descartada), rss mínima por ventana %.1f → %.1f MB (delta mínimos %.2f MB), rss pico %.1f MB, cpu_total=%.2f%%",
		len(minPorCiclo), len(ventanas), fMin, lMin, deltaMin, peakD, cpuD)
	// §9.4: sin fuga — se comparan los mínimos de las ventanas 2..N (el
	// delta bruto lo domina el ratchet de picos de Save y el transitorio del
	// arranque, que NO son señal de fuga). Umbral intacto: < 5 MB.
	if deltaMin > 5 {
		t.Errorf("escenario D: la RSS mínima por ventana creció %.2f MB tras %d ventanas (> 5 MB: fuga por ciclo, §9.4)", deltaMin, len(ventanas))
	}
	assertDual(t, Assertion{
		Scenario: "escenario D: corrida larga con ciclos", Metric: "rss_peak_mb", Unit: "MB",
		Measured: peakD, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSMaxMB, BaseWeak: rssWeak,
	})
	_ = cpuD

	// ---- RSS pico GLOBAL del presupuesto bajo el cap absoluto (§1.1.5) ----
	assertDual(t, Assertion{
		Scenario: "RSS pico global (one-shot + reposo + tormenta + ciclos)", Metric: "rss_peak_mb", Unit: "MB",
		Measured: globalPeak, Base: rssHalfBase, Margin: caps.RSSMargin, Cap: caps.RSSMaxMB, BaseWeak: rssWeak,
	})

	t.Logf("REPORTE resbudget (%s): bases minimal=%.1f MB media=%.1f MB cpu_idle=%.2f%% | A once=%.1fs rss=%.1f MB | "+
		"C reposo cpu=%.2f%% rss_delta=%.2f MB | B tormenta cpu=%.2f%% rss=%.1f MB | "+
		"D %d ciclos rss_min %.1f→%.1f MB (delta %.2f) | global rss=%.1f MB | caps one-shot<%.0f MB, residente<%.0f MB, cpu<%.1f%%/%.1f%%, margen rss×%.2f, cpu+%.2f pts",
		PlatformString(), base.RSSPeakMB, rssHalfBase, base.CPUIdlePct, durA.Seconds(), peakA,
		avgIdle, deltaIdle, avgStorm, peakStorm, ciclos, fMin, lMin, deltaMin, globalPeak,
		caps.RSSOnceMaxMB, caps.RSSMaxMB, caps.CPUIdlePercent, caps.CPUStormPercent, caps.RSSMargin, caps.CPUMarginPoints)
}

// escaladoMargenMB es el margen ADITIVO fijo del test de escalado (§9.4/T5):
// pico(1/5) ≤ pico(1/10) + escaladoMargenMB. RE-MEDIDO con el datadir LIMPIO
// en cada corrida (los cursores persistidos hacían que las corridas 2 y 3 no
// releyeran: 4.52 s → 0.63 s, y el pico era arranque + contabilidad, no el
// escaneo): 1/10 = 22.7 MB, 1/5 = 29.1–30.0 MB → delta +6.3–7.6 MB al
// duplicar el árbol de 5.9 → 23.8 MB. 10 MB deja ~1.3× de holgura sobre ese
// delta (el working set es ruidoso entre corridas) y sigue siendo MENOS que
// la mitad del árbol que se duplica (23.8 MB): si el pico creciera con el
// input —p. ej. volver a materializar el estado de dedup en memoria— el
// salto lo supera y el test salta.
const escaladoMargenMB = 10.0

// TestEscaladoPicoAcotado (T5, §9.4): el pico del one-shot crece de forma
// ACOTADA al duplicar el árbol del generador §9.4 — 1/10 (½ de 1/5) vs 1/5
// del árbol completo, en el MISMO runner y con el MISMO binario real. Mide
// ×2 corridas por escala (el working set es ruidoso) y toma el máximo.
//
// Por qué debe ser acotado/sublineal: el coste del pico es el ESCANEO
// (streaming línea a línea, buckets acotados) y el estado de dedup H1 vive POR
// FILAS en SQLite (v1.10), no en un documento en memoria; duplicar fuentes no
// duplica el working set (medido: +6.3–7.6 MB al duplicar el árbol). Cada
// corrida MEDIDA parte de un datadir limpio (cursor a 0):
// con los cursores persistidos el one-shot no re-lee nada y el pico medido
// sería el arranque + la contabilidad del cursor, no el barrido — una
// regresión que acumulara estado proporcional al árbol durante el escaneo no
// se detectaría. La aserción es el detector de que el pico real sigue siendo
// acotado/sublineal: si alguien vuelve a materializar el estado de todas las
// fuentes, 1/5 lo paga y el margen fijo salta.
func TestEscaladoPicoAcotado(t *testing.T) {
	if testing.Short() {
		t.Skip("test de escalado omitido en -short (medición en tiempo real)")
	}
	bin := buildBinario(t)
	const designSlugs, designLineas, sesionesPorSlug = 50, 2000, 20

	medirEscala := func(num, den int, etiqueta string) (float64, float64, int) {
		t.Helper()
		slugs := max(designSlugs*num/den, 2)
		lineas := max(designLineas*num/den, 4)
		home, datadir, _ := runDirs(t)
		writeTestConfig(t, home)
		treeBytes := generarArbolClaudeCode(t, home, slugs, sesionesPorSlug, lineas)
		// Calentamiento DESCARTADO: la PRIMERA ejecución del binario recién
		// compilado paga la carga del ejecutable en el working set (medido:
		// 59.7 MB en frío vs ~29 MB en caliente para el MISMO árbol de
		// 5.9 MB). Sin calentar, el orden de las escalas decidiría el
		// resultado y el test mediría el file cache, no el escalado.
		_, _, _ = runOnceChild(t, bin, home, 10*time.Minute)
		// Pero CADA corrida MEDIDA debe ver cursor a 0: los cursores viven en
		// buffer.db y, si sobreviven al calentamiento/corrida anterior, el
		// one-shot no re-lee ningún transcript (medido con el binario real:
		// 1.ª pasada 4.52 s, siguientes 0.63 s) y el pico medido sería el
		// arranque + contabilidad del cursor, NO el escaneo que el test debe
		// acotar. El binario sigue caliente; el datadir se descarta.
		peak := 0.0
		for i := 0; i < 2; i++ { // ×2: pico robusto ante el ruido del working set
			if err := os.RemoveAll(datadir); err != nil {
				t.Fatalf("limpiando el datadir antes de la corrida medida: %v", err)
			}
			_, p, _ := runOnceChild(t, bin, home, 10*time.Minute)
			peak = max(peak, p)
		}
		mb := float64(treeBytes) / (1 << 20)
		t.Logf("escalado %s: %d slugs × %d sesiones × %d líneas = %d sesiones, %.1f MB → rss_peak=%.1f MB",
			etiqueta, slugs, sesionesPorSlug, lineas, slugs*sesionesPorSlug, mb, peak)
		return peak, mb, slugs * sesionesPorSlug
	}

	peak10, mb10, ses10 := medirEscala(1, 10, "1/10")
	peak5, mb5, ses5 := medirEscala(1, 5, "1/5")

	// El árbol 1/5 es EXACTAMENTE el doble (slugs y líneas) — precondición
	// del detector: si no, el margen fijo no hablaría de escalado.
	if ses5 != 2*ses10 || mb5 < 1.8*mb10 {
		t.Fatalf("precondición de escalado rota: 1/10=%d sesiones/%.1f MB, 1/5=%d sesiones/%.1f MB (1/5 debe ser ×2)",
			ses10, mb10, ses5, mb5)
	}

	limite := peak10 + escaladoMargenMB
	t.Logf("ESCALADO (%s): pico 1/10=%.1f MB (%.1f MB de árbol) → 1/5=%.1f MB (%.1f MB de árbol), "+
		"delta=%+.1f MB, margen fijo=%.1f MB → límite %.1f MB",
		PlatformString(), peak10, mb10, peak5, mb5, peak5-peak10, escaladoMargenMB, limite)
	if peak5 > limite {
		t.Errorf("escalado NO acotado: pico 1/5 (%.1f MB) > pico 1/10 (%.1f MB) + %.1f MB = %.1f MB. "+
			"Duplicar el árbol duplicó el working set — ¿se volvió a materializar el estado de dedup en memoria? (§9.4/T5)",
			peak5, peak10, escaladoMargenMB, limite)
	}
}
