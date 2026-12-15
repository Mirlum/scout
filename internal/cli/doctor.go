// `mirlum doctor` (§7 + riesgos R8/R12, §2.5, A1/D2-G2, C1 — paso 5 §12):
// chequeos activos con estado OK/WARN/FAIL/INFO, agrupados:
//
//	rutas: datadir/configdir/manifests.d resueltas por OS + escritura real.
//	hash.key: existencia, longitud, permisos (0600/DACL, §6.2) y huella vs
//	  meta.hash_key_id (R8: mismatch → FAIL con la explicación de pérdida de
//	  correlación de project_hash).
//	daemon: lock/liveness (C2) y frescura de muestras (C1) — reporta
//	  daemon_not_running y stale también aquí.
//	manifiestos: carga embebida + manifests.d (ADR-0007) y verificación del
//	  shape observado vs hashes de fixtures (A1): opencode → verificado
//	  contra host si hay datos; claude-code → schema_unverified HONESTO
//	  (nota: se cerrará con captura real, ORD); hermes → placeholder.
//	fuentes: para cada manifiesto, raíces resueltas: accesibilidad y los
//	  TRES archivos .db/-wal/-shm para SQLite (D2/G2: -wal sin -shm → WARN
//	  con la explicación del harness cerrado).
//	procesos: disponibilidad de la corroboración (R12: si el cwd no está
//	  disponible → WARN con lo que se pierde) y procesos vistos por harness.
//	rlimit: RLIMIT_NOFILE en POSIX (§2.5/R3); N/A en Windows.
//	buffer: salud (WAL, tamaño vs tope de disco §5, retención, outbox).
//	privacy (--privacy): allowlist vigente, campos hasheados, huella y una
//	  muestra de attrs para auditoría (§6.2).
//
// Exit 3 si hay FAILs (§7: "pendientes de verificación críticos").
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

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/daemon"
	"github.com/duvango/mirlum/internal/harness/manifest"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
	"github.com/duvango/mirlum/internal/watcher"
	"github.com/spf13/cobra"
)

// CheckState de los checks de doctor.
type CheckState string

const (
	CheckOK   CheckState = "OK"
	CheckWARN CheckState = "WARN"
	CheckFAIL CheckState = "FAIL"
	CheckINFO CheckState = "INFO"
)

// Check es UNA verificación de doctor (group + name la identifican).
type Check struct {
	Group  string     `json:"group"`
	Name   string     `json:"name"`
	State  CheckState `json:"state"`
	Detail string     `json:"detail"`
}

// DoctorOptions parametriza doctor.
type DoctorOptions struct {
	JSON    bool
	Privacy bool
}

func newDoctorCmd() *cobra.Command {
	var opts DoctorOptions
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Chequeos activos del entorno, manifiestos, fuentes, clave de hash y buffer (§7)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			opts.JSON, _ = c.Flags().GetBool("json")
			opts.Privacy, _ = c.Flags().GetBool("privacy")
			// Mecanismo ÚNICO de color (color.go), compartido con status.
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
	cmd.Flags().BoolVar(&opts.Privacy, "privacy", false, "imprime allowlist vigente, campos hasheados, huella hash_key_id y una muestra de attrs (§6.2)")
	return cmd
}

// checkBuilder acumula checks con conteo de FAILs.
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

// runDoctor ejecuta todos los chequeos (devuelve checks y exit code).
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
			// El buffer existe pero no es abrible: FAIL con el mensaje claro
			// del store (versión futura, permisos D2...). El resto de checks
			// de buffer se omiten honestamente.
			b.add("buffer", "apertura readonly (D5)", CheckFAIL, err.Error())
			bufferExists = false
		} else {
			defer st.Close()
			if meta, err = st.MetaAll(ctx); err != nil {
				return nil, 1, fmt.Errorf("doctor: leyendo meta: %w", err)
			}
		}
	}

	checkPaths(b, ps, cfg)
	checkHashKey(b, ps, meta, bufferExists)
	checkDaemon(b, ps, cfg, st, now)
	checkManifests(b, ps, st)
	checkSources(b, cfg)
	checkProcesses(ctx, b, st)
	checkNOFILE(b)
	checkBuffer(b, ps, cfg, st, now, meta)
	if opts.Privacy {
		checkPrivacy(ctx, b, ps, cfg, st)
	}

	exit := 0
	if b.fails > 0 {
		exit = 3 // §7: pendientes críticos / FAIL → exit 3
	}
	return b.checks, exit, nil
}

// ---------------------------------------------------------------- rutas

func checkPaths(b *checkBuilder, ps paths.PathSet, cfg config.Config) {
	g := "rutas"
	// datadir: resuelta y ESCRIBIBLE (prueba real con un archivo temporal
	// dentro del datadir del PROPIO mirlum, principio 1).
	if st, err := os.Stat(ps.Datadir); err != nil || !st.IsDir() {
		b.add(g, "datadir", CheckWARN, ps.Datadir+" no existe todavía (el primer `mirlum watch` lo crea)")
	} else if err := probeWritableFile(ps.Datadir); err != nil {
		b.add(g, "datadir", CheckFAIL, ps.Datadir+" sin permisos de escritura: "+err.Error())
	} else {
		b.add(g, "datadir", CheckOK, ps.Datadir+" resuelta y escribible")
	}
	// configdir: su ausencia NO es error (defaults del diseño, D8).
	if st, err := os.Stat(ps.ConfigDir); err != nil || !st.IsDir() {
		b.add(g, "configdir", CheckINFO, ps.ConfigDir+" no existe — sin config: defaults del diseño (D8)")
	} else {
		b.add(g, "configdir", CheckOK, ps.ConfigDir+" resuelta")
	}
	// manifests.d (ADR-0007).
	if st, err := os.Stat(ps.ManifestsD); err != nil || !st.IsDir() {
		b.add(g, "manifests.d", CheckINFO, ps.ManifestsD+" no existe — solo manifiestos embebidos (ADR-0007)")
	} else {
		b.add(g, "manifests.d", CheckOK, ps.ManifestsD+" presente (overrides activos, ADR-0007)")
	}
}

// ---------------------------------------------------------------- hash.key (R8)

func checkHashKey(b *checkBuilder, ps paths.PathSet, meta map[string]string, bufferExists bool) {
	g := "hash.key"
	key, err := redactLoad(ps.HashKey)
	switch {
	case err == nil:
		b.add(g, "existencia/longitud", CheckOK, ps.HashKey+" (32 bytes, §6.2)")
	case err == errNoKey:
		b.add(g, "existencia/longitud", CheckWARN, ps.HashKey+" no existe todavía (el primer arranque del daemon la genera)")
	case err != nil:
		b.add(g, "existencia/longitud", CheckFAIL, err.Error())
	default:
		b.add(g, "existencia/longitud", CheckFAIL, "estado de clave no reconocido")
	}
	if err != nil {
		return // sin clave no hay nada más que verificar aquí
	}
	if ok, detail := keyPermsOK(ps.HashKey); ok {
		b.add(g, "permisos", CheckOK, detail)
	} else {
		b.add(g, "permisos", CheckWARN, detail)
	}
	// Huella vs meta.hash_key_id (R8): si no coincide, los project_hash
	// existentes dejaron de correlacionar (irrecuperable por diseño: la clave
	// nunca sale del host).
	if !bufferExists {
		b.add(g, "huella (R8)", CheckINFO, "sin buffer: sin meta.hash_key_id contra qué comparar")
		return
	}
	want := meta["hash_key_id"]
	got := key.Fingerprint()
	switch {
	case want == "":
		b.add(g, "huella (R8)", CheckWARN, "meta.hash_key_id ausente: el buffer no registra la clave que generó sus project_hash (R8)")
	case want != got:
		b.add(g, "huella (R8)", CheckFAIL, fmt.Sprintf(
			"la huella de hash.key (%s) NO coincide con meta.hash_key_id (%s): los project_hash existentes dejaron de ser correlacionables — el mismo proyecto aparecerá como proyecto distinto y la continuidad histórica está irrecuperable por diseño (la clave nunca sale del host, R8/§6.2)",
			got, want))
	default:
		b.add(g, "huella (R8)", CheckOK, "huella "+got+" coincide con meta.hash_key_id (R8: correlación local intacta)")
	}
}

// ---------------------------------------------------------------- daemon (C2/C1)

// checkDaemon evalúa la salud del daemon (C2/C1) vía SaludDaemon (salud.go):
// la MISMA lógica que consume `status` para su cabecera y su campo daemon
// (unificación: no dos lógicas de diagnóstico).
func checkDaemon(b *checkBuilder, ps paths.PathSet, cfg config.Config, st *store.Store, now time.Time) {
	g := "daemon"
	// Frescura (C1): la última muestra del buffer vs stale_after (el insumo
	// del diagnóstico compartido).
	var newest int64
	samples := 0
	inventarioOK := true
	if st != nil {
		views, err := st.LoadAgentViews(context.Background())
		if err != nil {
			b.add(g, "frescura (C1)", CheckWARN, "inventario no legible: "+err.Error())
			inventarioOK = false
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
	// Encargo 6 (req 5): la supervisión se sondea UNA vez y entra en el
	// diagnóstico compartido (check propio abajo; aquí alimenta la cabecera
	// del daemon).
	sup := sondearSupervision()
	sal, err := sondearSaludDaemon(ps, cfg, now, newest, sup)
	switch {
	case err != nil:
		b.add(g, "lock/liveness (C2)", CheckWARN, "sondeo no disponible: "+err.Error())
	case sal.Running:
		b.add(g, "lock/liveness (C2)", CheckOK, sal.livenessDetalle())
	default:
		b.add(g, "lock/liveness (C2)", CheckWARN, sal.livenessDetalle())
	}
	// Frescura (C1) — la MISMA evaluación Stale() que status/evalEstadoInRead.
	switch {
	case st == nil:
		b.add(g, "frescura (C1)", CheckINFO, "sin buffer: sin muestras que evaluar")
	case !inventarioOK:
		// ya reportado arriba (WARN del inventario)
	case samples == 0:
		b.add(g, "frescura (C1)", CheckINFO, "el buffer no tiene muestras todavía (corre `mirlum watch --once` o el daemon)")
	case sal.Stale():
		b.add(g, "frescura (C1)", CheckWARN, fmt.Sprintf("la última muestra es más vieja que stale_after (%s): los estados en lectura serán UNKNOWN stale (C1) — corre el daemon para refrescar", humanDur(sal.StaleAfter)))
	default:
		// humanAgo ya compone "hace X" — no repetirlo aquí (salida real:
		// "última muestra hace 4m", no "hace hace 4m").
		b.add(g, "frescura (C1)", CheckOK, sal.frescuraDetalle())
	}
	// Encargo 6 (req 5): check nuevo de SUPERVISIÓN — ¿hay supervisión
	// instalada (con reinicio automático)? El estado del check depende de
	// si hubo daemon (lock/buffer) para exigirla.
	checkSupervision(b, ps, sal)
}

// checkSupervision (Encargo 6, req 5): el check de doctor de la supervisión
// (install la configura en la tarea/unidad/plist del usuario; jamás se
// duplica). Con daemon corriendo y sin supervisión es INFO (estado legítimo
// — se decide con install); con daemon caído y sin supervisión es WARN
// accionable: nadie lo relanzará.
func checkSupervision(b *checkBuilder, ps paths.PathSet, sal SaludDaemon) {
	g := "supervisión (Encargo 6)"
	s := sal.Supervision
	if s == nil {
		b.add(g, "estado", CheckINFO, "supervisión no sondeada")
		return
	}
	// ¿Hubo daemon aquí? (lock o buffer existente — InstallFlujoIntegrado
	// no exige install previo para correr `watch` a mano).
	huboDaemon := fileExists(ps.DaemonLock) || fileExists(ps.Buffer)
	switch {
	case s.Err != "":
		b.add(g, "estado", CheckWARN, "sondeo no disponible: "+s.Err)
	case s.Installed && s.Restart:
		b.add(g, "estado", CheckOK, s.Detail)
	case s.Installed:
		b.add(g, "estado", CheckWARN, s.Detail)
	case huboDaemon:
		b.add(g, "estado", CheckWARN, s.Detail+" — el daemon NO se relanza solo si muere (Encargo 6: lo configura `mirlum install`)")
	default:
		b.add(g, "estado", CheckINFO, s.Detail)
	}
}

// ---------------------------------------------------------------- manifiestos (A1)

func checkManifests(b *checkBuilder, ps paths.PathSet, st *store.Store) {
	g := "manifiestos"
	embedded, errs, err := manifest.LoadEmbedded()
	if err != nil {
		b.add(g, "carga embebida", CheckFAIL, err.Error())
		return
	}
	b.add(g, "carga embebida", CheckOK, fmt.Sprintf("%d manifiestos embebidos", len(embedded)))
	// Overrides (ADR-0007): un manifiesto inválido deshabilita solo ese harness.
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
			b.add(g, "overrides manifests.d", CheckOK, fmt.Sprintf("%d override(s) aplicados", len(over)))
		}
	}
	_ = errs

	// Verificación del shape observado vs hashes de fixtures (A1, §9.5).
	var obs []store.SchemaObsRow
	if st != nil {
		var err error
		obs, err = st.LoadSchemaObservations(context.Background())
		if err != nil {
			b.add(g, "schema_observations", CheckWARN, "no legibles: "+err.Error())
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
			b.add(g, name, CheckINFO, "sin buffer: sin observación de schema aún (corre watch para muestrear)")
		case !observed:
			b.add(g, name, CheckWARN, "sin observación de schema en el buffer (A1): corre `mirlum watch --once`")
		case obs.SchemaHash == "" && obs.SampleUnknown > 0:
			b.add(g, name, CheckWARN, "shape ilegible registrado (A1): sample_unknown="+fmt.Sprint(obs.SampleUnknown))
		case daemonHashKnown(obs.SchemaHash):
			b.add(g, name, CheckOK, fmt.Sprintf("schema verificado contra fixtures reales del host (A1, hash %s…)", shortHash(obs.SchemaHash)))
		default:
			b.add(g, name, CheckWARN, fmt.Sprintf("schema_unverified: hash %s… sin fixture conocido (A1) — UNKNOWN honesto hasta captura real (§9.5)", shortHash(obs.SchemaHash)))
		}
		// Incertidumbres declaradas del diseño (§12 ORD, §2.3): el host no
		// tiene claude-code (manifiesto DOCUMENTAL) y hermes entra después.
		switch h {
		case "claude-code":
			b.add(g, h+" nota", CheckWARN, "manifiesto DOCUMENTAL (ORD v1.3): schema_unverified hasta captura real de una instalación — se cerrará con fixtures reales (§12 paso 7)")
		case "hermes":
			b.add(g, h+" nota", CheckWARN, "manifiesto placeholder (§2.3): verify pending — construcción diferida al siguiente hito (§12)")
		}
	}
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// daemonHashKnown informa si un hash de schema observado es un fixture REAL
// validado (A1: la lista vive en daemon.KnownSchemaHashes).
func daemonHashKnown(hash string) bool {
	_, ok := daemon.KnownSchemaHashes[hash]
	return ok
}

// ---------------------------------------------------------------- fuentes (D2/G2)

func checkSources(b *checkBuilder, cfg config.Config) {
	g := "fuentes"
	embedded, errs, err := manifest.LoadEmbedded()
	if err != nil {
		b.add(g, "carga de manifiestos", CheckFAIL, err.Error())
		return
	}
	for f, e := range errs {
		b.add(g, "manifiesto "+f, CheckFAIL, e.Error())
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
			b.add(g, h, CheckINFO, "sin rutas resueltas para este OS (§2.0): not_installed para el harness")
			continue
		}
		for _, root := range roots {
			if err := readableDir(root); err != nil {
				if os.IsNotExist(err) {
					// §2.0/D3: la ruta resuelve pero no hay datos —
					// harness.not_installed para este OS, no es error.
					b.add(g, h+" "+baseOf(root), CheckINFO, "sin datos en "+baseOf(root)+": not_installed (§2.0/D3)")
				} else {
					b.add(g, h+" "+baseOf(root), CheckWARN, "raíz no listable (R2): "+err.Error())
				}
				continue
			}
			if m.Strategy == manifest.StrategySQLiteTableScan {
				checkSQLiteSource(b, g, h, root, dbFileOfManifest(m))
				continue
			}
			n := countSubDirs(root)
			b.add(g, h+" "+baseOf(root), CheckOK, fmt.Sprintf("raíz accesible (%d dir de proyecto/sesión, D9)", n))
		}
	}
}

// checkSQLiteSource verifica la BD y sus sidecars (D2/G2): los TRES archivos
// .db/-wal/-shm legibles para leer una BD viva en WAL; -wal SIN -shm → WARN
// (harness cerrado: los datos recientes viven SOLO en el WAL y un lector
// readonly no puede abrir WAL sin wal-index — jamás se recupera el -shm).
func checkSQLiteSource(b *checkBuilder, g, harness, root, dbFile string) {
	if dbFile == "" {
		dbFile = "opencode.db" // §3.3 default; un manifiesto sqlite sin params.db ya falló en carga
	}
	dbPath := joinPath(root, dbFile)
	if err := readableFile(dbPath); err != nil {
		if os.IsNotExist(err) {
			b.add(g, harness+" "+dbFile, CheckINFO, "sin "+dbFile+" en la raíz: instalación sin datos (D3)")
		} else {
			b.add(g, harness+" "+dbFile, CheckWARN, "BD no legible (R2): "+err.Error())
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
		b.add(g, harness+" sidecars", CheckWARN, "BD sin -wal/-shm: si la BD está en modo WAL y el harness está vivo, los datos recientes no son legibles (D2); si está cerrada, puede ser el checkpoint ya aplicado")
	case walExists && !shmExists:
		// G2 (v1.5): harness cerrado con WAL sin checkpoint — verificado en el
		// host (modernc en mode=ro abriría y CREARÍA el -shm: prohibido).
		b.add(g, harness+" sidecars", CheckWARN, "-wal presente SIN -shm (harness cerrado, G2/D2): un lector readonly no puede abrir WAL sin wal-index y NO se recupera el -shm (PROHIBIDO escribir en el árbol del harness) — los datos del WAL jamás se reportan como frescos; fuente UNKNOWN source_unreadable hasta que el harness (o el sistema) checkpointee")
	case walOK && shmOK:
		b.add(g, harness+" sidecars", CheckOK, "BD viva legible: .db/-wal/-shm accesibles (D2/O7: lectura WAL sin bloquear al harness)")
	default:
		b.add(g, harness+" sidecars", CheckWARN, "sidecars con permisos parciales (D2): la lectura puede degradar a UNKNOWN source_unreadable")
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

// ---------------------------------------------------------------- procesos (R12)

func checkProcesses(ctx context.Context, b *checkBuilder, st *store.Store) {
	g := "procesos"
	harnesses := []string{"claude-code", "opencode", "hermes"}
	res, err := watcher.ProbeProcesses(ctx, harnesses)
	if err != nil {
		b.add(g, "muestreo", CheckWARN, "muestreo de procesos no disponible (corroboración A2 degradada): "+err.Error())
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
			b.add(g, h, CheckOK, fmt.Sprintf("%d proceso(s) vivo(s) del harness; asociación por sesión disponible (cwd legible)", hp.Procs))
		case hp.Procs > 0:
			// R12: sin cwd la asociación por sesión NO se emite; el CRITICAL
			// por sesión degrada a corroboración por harness — degradación
			// EXPLÍCITA, nunca un CRITICAL sin enlace verificado.
			b.add(g, h, CheckWARN, fmt.Sprintf("%d proceso(s) vivo(s) pero cwd NO legible: asociación por sesión no disponible — el CRITICAL por sesión degrada a corroboración por harness (R12: se pierde 'murió la sesión X', queda 'murió el harness')", hp.Procs))
		default:
			b.add(g, h, CheckINFO, "sin procesos vivos en este muestreo (corroboración best-effort, A2)")
		}
	}
	if total == 0 {
		b.add(g, "resumen", CheckINFO, "ningún harness con procesos vivos: la liveness primaria queda SOLO en la actividad de fuentes en disco (ADR-0003)")
	}
	_ = cwdAny
}

// ---------------------------------------------------------------- rlimit (§2.5)

func checkNOFILE(b *checkBuilder) {
	g := "rlimit (§2.5)"
	nf := watcher.NOFILENow()
	if nf.N_A {
		b.add(g, "RLIMIT_NOFILE", CheckINFO, "no aplica en esta plataforma (RDCW recursivo nativo, §2.0/R3)")
		return
	}
	if nf.Err != nil {
		b.add(g, "RLIMIT_NOFILE", CheckWARN, "no se pudo leer el límite: "+nf.Err.Error())
		return
	}
	detail := fmt.Sprintf("soft %d / hard %d (kqueue abre descriptor POR ARCHIVO en macOS, R3)", nf.Soft, nf.Hard)
	switch {
	case nf.Hard < 1024:
		b.add(g, "RLIMIT_NOFILE", CheckWARN, detail+" — hard limit BAJO: el watcher degrada al hot set agresivo y doctor lo reporta; nunca EMFILE silencioso (§2.5)")
	case nf.Soft < 1024:
		b.add(g, "RLIMIT_NOFILE", CheckWARN, detail+" — soft limit bajo: el daemon lo sube al arrancar (soft→hard); si no puede, hot set más agresivo (§2.5)")
	default:
		b.add(g, "RLIMIT_NOFILE", CheckOK, detail)
	}
}

// ---------------------------------------------------------------- buffer

func checkBuffer(b *checkBuilder, ps paths.PathSet, cfg config.Config, st *store.Store, now time.Time, meta map[string]string) {
	g := "buffer"
	if st == nil {
		b.add(g, "salud", CheckINFO, "sin buffer (corre `mirlum watch` primero): sin salud que reportar")
		return
	}
	size := bufferSize(ps.Buffer)
	wal, shm := bufferSidecars(ps.Buffer)
	detail := fmt.Sprintf("%s (%d bytes)", ps.Buffer, size)
	switch {
	case wal && shm:
		detail += ", WAL activo (§5)"
	case wal:
		detail += ", -wal presente sin -shm"
	default:
		detail += ", sin sidecars WAL (buffer no abierto en escritura ahora mismo)"
	}
	b.add(g, "salud", CheckOK, detail)
	// Identidad (Encargo 7/I6): hoy solo la migración y los tests escriben
	// identity_version/identity_migrated — nadie los LEÍA. El doctor reporta
	// el contrato declarado; un valor no-1 o una migración pendiente → WARN.
	switch iv := meta["identity_version"]; iv {
	case "":
		b.add(g, "identidad (I6)", CheckWARN, "meta.identity_version ausente: buffer creado antes del contrato de identidad v1 (Encargo 7) — la próxima apertura del daemon en modo escritura lo escribe")
	case "1":
		if n := meta["identity_migrated"]; n != "" {
			b.add(g, "identidad (I6)", CheckOK, "contrato de identidad v1 (migración 1.2/1.3→1.4 aplicada: "+n+" fila(s) fusionada(s))")
		} else {
			b.add(g, "identidad (I6)", CheckOK, "contrato de identidad v1 (sin migración: el buffer nació ya en el contrato)")
		}
	default:
		b.add(g, "identidad (I6)", CheckWARN, "meta.identity_version = "+iv+" no reconocido (vigente '1', I6): actualiza mirlum — los agent_id pueden seguir otra composición")
	}
	if cap := int64(cfg.Retention.DiskCapMB) * 1024 * 1024; cap > 0 && size > cap {
		b.add(g, "tope de disco (§5)", CheckWARN, fmt.Sprintf("el buffer (%d bytes) supera el tope configurado (%d MB): la compactación es agresiva y doctor lo reporta (§5)", size, cfg.Retention.DiskCapMB))
	} else {
		b.add(g, "tope de disco (§5)", CheckOK, fmt.Sprintf("%d bytes de %d MB configurados", size, cfg.Retention.DiskCapMB))
	}
	ctx := context.Background()
	if n, err := st.CountRawSamples(ctx); err != nil {
		b.add(g, "muestras crudas", CheckWARN, err.Error())
	} else {
		b.add(g, "muestras crudas", CheckINFO, fmt.Sprintf("%d filas (retención %d días, C5)", n, cfg.Retention.RawDays))
	}
	if ostats, err := st.LoadOutboxStats(ctx); err != nil {
		b.add(g, "sync_outbox", CheckWARN, err.Error())
	} else {
		b.add(g, "sync_outbox", CheckINFO, fmt.Sprintf("%d fila(s), %d pendiente(s) (hito 1: sin push, §5)", ostats.Total, ostats.Pending))
	}
	if stats, err := st.LoadCursorStats(ctx); err != nil {
		b.add(g, "cursors", CheckWARN, err.Error())
	} else {
		oldest := "—"
		if stats.StaleSource != "" {
			oldest = truncate(stats.StaleSource, 24) + " (" + humanAgo(stats.OldestAt, now.UnixMilli()) + ")"
		}
		b.add(g, "cursors", CheckINFO, fmt.Sprintf("%d fuente(s) con cursor; la más vieja: %s (fuente-segura hasheada, C4)", stats.Total, oldest))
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
		b.add(g, "allowlist "+h, CheckINFO, fmt.Sprintf("allow [%s]; hash (HMAC local, §6.2) [%s]",
			strings.Join(m.Allow, ", "), strings.Join(m.Hash, ", ")))
	}
	if cfg.Privacy.AllowlistExtra != nil {
		b.add(g, "allowlist_extra", CheckINFO, fmt.Sprintf("%v (SOLO puede restringir más, §7)", cfg.Privacy.AllowlistExtra))
	}
	if key, err := redactLoad(ps.HashKey); err == nil {
		b.add(g, "huella hash_key_id (§6.2)", CheckINFO, key.Fingerprint()+" (la clave NUNCA viaja: no está en buffer, ni logs, ni outbox — R8)")
	} else {
		b.add(g, "huella hash_key_id (§6.2)", CheckINFO, "sin clave local todavía (primer arranque del daemon la genera)")
	}
	// agent_locations (v1.6, punto 3): la ÚNICA tabla con la ruta en claro,
	// LOCAL-ONLY por diseño — aquí se declara la frontera SIN imprimir
	// ninguna ruta (el reporte de privacidad no lleva rutas, §6.2).
	policy := strings.ToLower(strings.TrimSpace(cfg.Paths.PathPolicy))
	if policy == "" {
		policy = "hash"
	}
	b.add(g, "agent_locations (v1.6, LOCAL-ONLY)", CheckINFO, fmt.Sprintf(
		"ubicación y nombre legible del agente SOLO en el buffer local: jamás en samples/attrs/sync_outbox/export por defecto ni logs; paths.path_policy = %s (rige el export/push futuro, NUNCA status local; clear = el export lleva rutas en claro)", policy))
	if st == nil {
		b.add(g, "muestra de attrs", CheckINFO, "sin buffer: sin muestra para auditoría")
		return
	}
	views, err := st.LoadAgentViews(ctx)
	if err != nil {
		b.add(g, "muestra de attrs", CheckWARN, err.Error())
		return
	}
	for _, v := range views {
		if v.SampleAttrsJSON == "" {
			continue
		}
		var pretty map[string]any
		if json.Unmarshal([]byte(v.SampleAttrsJSON), &pretty) == nil {
			if raw, err := json.Marshal(pretty); err == nil {
				b.add(g, "muestra de attrs", CheckINFO, "agent "+truncate(v.AgentID, 40)+": "+truncate(string(raw), 300)+" (solo-métricas, ≤ 8 KB, §5)")
				break
			}
		}
	}
}

// ---------------------------------------------------------------- install/uninstall

// renderSteps imprime el resumen accionable de install/uninstall (tabla
// [ESTADO] paso: detalle) + las notas de cierre. En JSON codifica los pasos.
// El color NO se decide aquí con isTTY: consulta la ÚNICA puerta
// (colorEnabled, color.go) que el comando resolvió al arrancar.
func renderSteps(w *os.File, cmdName string, steps []Check, asJSON, failed bool) {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		// contract_version (paso 2): el contrato de salida --json declara su
		// propia versión, independiente del schema_version del buffer.
		_ = enc.Encode(map[string]any{"contract_version": ContractVersion, "command": cmdName, "steps": steps})
		return
	}
	fmt.Fprintf(w, "\n== %s ==\n", cmdName)
	for _, c := range steps {
		fmt.Fprintf(w, "[%s] %s: %s\n", colorDoctorState(c.State), c.Name, c.Detail)
	}
	fmt.Fprintf(w, "%s: %d paso(s)\n", cmdName, len(steps))
	switch {
	case cmdName == "install":
		if !failed {
			fmt.Fprintln(w, "→ Cierra y reabre el terminal para que el PATH nuevo surta efecto (si se modificó).")
			fmt.Fprintln(w, "→ Verifica con: mirlum doctor   (y `mirlum status` tras el primer ciclo)")
		}
	case failed:
		fmt.Fprintln(w, "→ uninstall terminó CON elementos críticos sin resolver (ver [FAIL] arriba): revisa y reintenta.")
	}
}

// ---------------------------------------------------------------- render

func renderDoctor(w *os.File, checks []Check, opts DoctorOptions) {
	if opts.JSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		// contract_version (paso 2): el contrato de salida --json declara su
		// propia versión, independiente del schema_version del buffer.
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
