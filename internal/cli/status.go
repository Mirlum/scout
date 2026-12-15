// `mirlum status` (§7, A3/A4/C1, X2, paso 5 §12): resumen del host.
//
//   - Lee el buffer en ModeReadOnly (D5: la BD es la interfaz — NUNCA toca al
//     daemon, ni loopback); la historia en samples NO se reescribe (C1).
//   - Evaluación EN LECTURA (C1): sobre cada agente activo re-evalúa el
//     estado: última muestra más vieja que stale_after → UNKNOWN `stale`;
//     daemon no vivo (lock huérfano/PID muerto) → UNKNOWN
//     `daemon_not_running`. Lock vivo pero muestra vieja = stale; PID muerto
//     o lock huérfano = daemon_not_running. El resultado sale como
//     model.EstadoConMotivo: un estado no-OK sin motivo es imposible
//     (req 1 del hito).
//   - Presentación (req 2): el motivo y la confianza van JUNTOS al estado —
//     en tabla (columnas compactas MOTIVO/CONF, truncadas; el valor completo
//     está en --json con reason/confidence) y en --json.
//   - Cabecera (req 3): salud del daemon (SaludDaemon, salud.go — la MISMA
//     lógica que doctor consume, req 4) + la hora de la última muestra;
//     daemon muerto → "daemon: no corriendo (PID X muerto / lock huérfano)".
//     Reloj inyectable (StatusOptions.Clock) para testear umbrales sin dormir.
//   - Ubicación y nombre legible (v1.6, punto 3): AGENTE muestra el nombre
//     legible (carpeta del proyecto + id corto de sesión, de agent_locations
//     LOCAL-ONLY §5) y la columna RAÍZ-hash se REEMPLAZA por UBICACIÓN (ruta
//     con ~ para el home; "(desconocida)" si la fuente no la dio — R5: jamás
//     se reconstruye desde el slug). El --json NO lleva working_directory
//     SALVO con --with-paths (compartible por defecto); display_name
//     (basename + id corto) sí viaja siempre.
//   - "Agentes" = SESIONES RAÍZ activas dentro de status.active_window
//     (default 24 h, A3): las hijas (parent_agent_id poblado, D6) se muestran
//     ANIDADAS bajo su padre y NO inflan el conteo (X2). --all las muestra
//     todas (y los agentes fuera de la ventana).
//   - A4 dos caminos: con buffer → lectura readonly (< 1 s, criterio §13);
//     sin buffer → camino frío: barrido one-shot EN-PROCESO (mismo pipeline,
//     sin persistir NADA) con aviso explícito y objetivo < 30 s.
//   - Sin buffer y sin nada que escanear → mensaje claro "corre `mirlum
//     watch` primero" (nunca stacktrace).
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/duvango/mirlum/internal/agentloc"
	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/daemon"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
	"github.com/spf13/cobra"
)

// StatusOptions parametriza el reporte (flags de la CLI + config). Clock es
// el reloj INYECTABLE (C1: los umbrales stale/daemon_not_running se testean
// sin dormir; nil = reloj del sistema).
type StatusOptions struct {
	JSON      bool
	Harness   string
	Estado    string
	Agent     string
	Window    time.Duration // 0 = config status.active_window
	All       bool          // --all (X2): todas las sesiones, fuera de ventana también
	WithPaths bool          // --with-paths (v1.6): el --json lleva working_directory
	Live      bool          // --live (v1.6, punto 4): la vista en vivo (live.go)
	Clock     Clock
}

// Clock es el reloj de status (inyectable para testear los umbrales C1).
type Clock interface{ Now() time.Time }

// systemClock es el reloj real (default).
type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// now devuelve el instante de la evaluación (inyección de reloj, C1).
func (o StatusOptions) now() time.Time {
	if o.Clock != nil {
		return o.Clock.Now()
	}
	return systemClock{}.Now()
}

// AgentStatus es la fila de UN agente en la vista de status (con hijos
// anidados, X2/D6).
type AgentStatus struct {
	AgentID      string `json:"agent_id"`
	Harness      string `json:"harness"`
	Estado       string `json:"estado"` // re-evaluado EN LECTURA (C1)
	Reason       string `json:"reason"` // motivo SIEMPRE presente (§1.5)
	Confidence   string `json:"confidence,omitempty"`
	Model        string `json:"model,omitempty"`
	TokensWindow int64  `json:"tokens_window"`
	// TokensTotalIn/Out (Encargo 9): los ACUMULADOS de la sesión que viven en
	// los attrs de la última muestra (attrs.tokens_input/_output, §5: los
	// attrs de la muestra son acumulados del harness, no deltas de ventana).
	// nil = la última muestra NO trajo el acumulado (sin datos); 0 = cero
	// REAL medido. La distinción "0 medido vs sin datos" de la tabla la
	// cubre el MOTIVO del estado (§1.5); aquí el pointer preserva también la
	// del --json sin inventar semántica nueva.
	TokensTotalIn  *int64  `json:"tokens_total_in,omitempty"`
	TokensTotalOut *int64  `json:"tokens_total_out,omitempty"`
	CostWindow     float64 `json:"cost_usd_window"`
	HasCost        bool    `json:"has_cost"`
	ProjectHash    string  `json:"project_hash,omitempty"` // hash, jamás ruta (§6.2)
	// DisplayName (v1.6): nombre legible '<carpeta-del-proyecto> <id-corto>'
	// (p. ej. "mi-proyecto b3f5F"). ES COMPARTIBLE (solo el basename del
	// proyecto + id corto): el --json por defecto lo lleva SIEMPRE.
	DisplayName string `json:"display_name,omitempty"`
	// WorkDir es la ubicación INTERNA (ruta en claro, LOCAL-ONLY): la tabla
	// local la muestra SIEMPRE; el --json SOLO con --with-paths (v1.6: un
	// JSON redirigido y compartido no filtra rutas por accidente).
	WorkDir string `json:"-"`
	// WorkingDirectory sale en el --json SOLO con --with-paths (v1.6).
	WorkingDirectory string `json:"working_directory,omitempty"`
	LastSampleMS     int64  `json:"last_sample_ms"`
	LastSeenMS       int64  `json:"last_seen_ms"`
	// PrevEstado (Encargo 8, req 6): el ÚLTIMO ESTADO CONOCIDO del contrato
	// (el persistido en la última muestra) cuando la re-evaluación en
	// lectura degradó la fila a UNKNOWN (daemon_not_running / stale). SOLO
	// presentación: `json:"-"` — el contrato del --json NO cambia (§1.5: es
	// información adicional, nunca sustituto del estado). La tabla lo
	// muestra ATENUADO con su antigüedad: "UNKNOWN (OK hace 20 h)".
	PrevEstado string         `json:"-"`
	Children   []*AgentStatus `json:"children,omitempty"`
}

// DaemonStatus es el estado del daemon visto en lectura (C1/C2). Encargo 6:
// añade el estado de la SUPERVISIÓN (install/uninstall la gestionan — este
// campo solo consulta) y la estimación de la caída (down_since_ms: la última
// escritura del buffer; 0 = sin dato). Claves ADITIVAS: nada publicado
// cambia (§7).
type DaemonStatus struct {
	Running   bool   `json:"running"`
	LockPath  string `json:"lock_path"`
	HolderPID int    `json:"holder_pid,omitempty"`
	PIDAlive  bool   `json:"pid_alive"`
	Reason    string `json:"reason"`
	// Encargo 6 (req 4): "instalada (reinicio automático)" / "no instalada
	// (corre `mirlum install`)" / "" = no sondeada.
	Supervision string `json:"supervision,omitempty"`
	DownSinceMS int64  `json:"down_since_ms,omitempty"`
}

// StatusSummary es el resumen superior (la "pregunta de producto": ¿cuántos
// agentes tengo y cuánto consumieron?).
type StatusSummary struct {
	WindowMS  int64          `json:"window_ms"`
	Agents    int            `json:"agents"` // SESIONES RAÍZ mostradas (X2)
	Children  int            `json:"children"`
	ByEstado  map[string]int `json:"by_estado"`
	Tokens    int64          `json:"tokens_window"` // raíces + hijos mostrados
	Cost      float64        `json:"cost_usd_window"`
	HasCost   bool           `json:"has_cost"`
	NoSamples int            `json:"without_samples"` // raíces omitidas por no tener muestra aún
}

// StatusView es la salida completa de status (tabla y --json salen de aquí).
type StatusView struct {
	GeneratedAtMS int64          `json:"generated_at_ms"`
	ColdPath      bool           `json:"cold_path"`
	WindowMS      int64          `json:"window_ms"`
	LastSampleMS  int64          `json:"last_sample_ms"` // la MÁS reciente del buffer (0 = sin muestras)
	Daemon        DaemonStatus   `json:"daemon"`
	Summary       StatusSummary  `json:"summary"`
	Agents        []*AgentStatus `json:"agents"`
	// ContractVersion (paso 2, RF-0.11/RNF-08): versión del contrato de
	// salida --json. SIEMPRE presente (sin omitempty): sale también en el
	// camino frío. Es independiente del schema_version del buffer — no se
	// lee del buffer, es la constante del paquete cli.ContractVersion. Se
	// declara al FINAL para no alterar el orden de las claves existentes.
	ContractVersion string `json:"contract_version"`
}

// anyUnknown informa si algún agente MOSTRADO quedó UNKNOWN (exit 3, §7):
// recorre el árbol completo — una hija UNKNOWN también lo es (§7: UNKNOWN
// persistente, en raíz o anidada bajo su padre, X2/D6).
func (v *StatusView) anyUnknown() bool {
	var walk func(as []*AgentStatus) bool
	walk = func(as []*AgentStatus) bool {
		for _, a := range as {
			if a.Estado == string(model.EstadoUnknown) || walk(a.Children) {
				return true
			}
		}
		return false
	}
	return walk(v.Agents)
}

func newStatusCmd() *cobra.Command {
	var opts StatusOptions
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Estado de los agentes locales (ventana activa; lectura readonly del buffer, §7)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			opts.JSON, _ = c.Flags().GetBool("json")
			// Mecanismo ÚNICO de color (color.go): resuelto UNA vez aquí; el
			// render consulta colorEnabled() — nada de opts.Colors.
			setupColorMode(c, cfg, os.Stdout)
			if w, _ := c.Flags().GetString("window"); strings.TrimSpace(w) != "" {
				d, perr := time.ParseDuration(w)
				if perr != nil {
					return fmt.Errorf("--window %q no es una duración (p. ej. 24h, 48h): %w", w, perr)
				}
				opts.Window = d
			}
			if opts.Live {
				// Vista en vivo (v1.6, punto 4): refresco LOCAL, cada ciclo
				// abre/lee/cierra la conexión (live.go). Ctrl+C sale limpio.
				raw, _ := c.Flags().GetString("interval")
				iv, iverr := resolverInterval(raw, os.Stderr)
				if iverr != nil {
					return iverr
				}
				_, _, err := runStatusLive(c.Context(), ps, cfg, opts, iv, os.Stdout, os.Stderr)
				return err
			}
			exit, _, err := runStatus(c.Context(), ps, cfg, opts, os.Stderr)
			if err != nil {
				return err
			}
			if exit == 3 {
				return ErrExit3
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&opts.Harness, "harness", "", "filtra por harness (claude-code|opencode|hermes)")
	cmd.Flags().StringVar(&opts.Estado, "estado", "", "filtra por estado del contrato (OK|WARNING|CRITICAL|UNKNOWN)")
	cmd.Flags().StringVar(&opts.Agent, "agent", "", "filtra por substring del id de agente")
	cmd.Flags().String("window", "", "override de status.active_window (A3; p. ej. 2h)")
	cmd.Flags().BoolVar(&opts.All, "all", false, "muestra TODAS las sesiones raíz e hijas, fuera de la ventana activa también (X2)")
	cmd.Flags().BoolVar(&opts.WithPaths, "with-paths", false, "en --json, incluye working_directory (v1.6: sin el flag, el JSON no lleva rutas — compartible por defecto)")
	cmd.Flags().BoolVar(&opts.Live, "live", false, "vista en vivo (v1.6, punto 4): refresca LOCALMENTE cada --interval leyendo el buffer (sin red, sin teclado; Ctrl+C sale y restaura la terminal)")
	cmd.Flags().String("interval", "2s", "intervalo de refresco del --live (default 2s; mínimo 500ms — valores menores se recalcan con aviso)")
	return cmd
}

// runStatus ejecuta el reporte (devuelve el exit code del §7 y la vista).
func runStatus(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, stderr io.Writer) (int, *StatusView, error) {
	// Encargo 6 (req 4/5): la supervisión se sondea UNA vez por invocación
	// (la cabecera la reporta; un subprocess por ciclo rompería el §9.4).
	sup := sondearSupervision()
	sal, err := sondearSaludDaemon(ps, cfg, opts.now(), 0, sup)
	daemonSt := daemonStatusDe(sal, err)
	window := ventanaStatus(opts, cfg)
	now := opts.now()

	if !fileExists(ps.Buffer) {
		return runStatusCold(ctx, ps, cfg, opts, sal, daemonSt, window, now, stderr)
	}
	return runStatusHot(ctx, ps, cfg, opts, sal, daemonSt, window, now)
}

// daemonStatusDe traduce UNA salud sondeada (salud.go) al DaemonStatus del
// JSON (§7) — compartido por status one-shot y cada ciclo del --live.
func daemonStatusDe(sal SaludDaemon, probeErr error) DaemonStatus {
	st := DaemonStatus{
		Running:     sal.Running,
		LockPath:    sal.Probe.Path,
		HolderPID:   sal.Probe.HolderPID,
		PIDAlive:    sal.Probe.PIDAlive,
		Reason:      sal.Probe.ReasonText(),
		Supervision: sal.Supervision.Header(), // "" = no sondeada (nil)
		DownSinceMS: sal.DownSinceMS,
	}
	if probeErr != nil {
		// Sondeo del lock no disponible (permisos/IO en el lockfile): el
		// diagnóstico del LOCK es honesto (C2) y la frescura (C1) sigue
		// evaluable con el struct parcial (salud.go) — el reporte NO se
		// aborta (unificación con doctor también en el camino de error).
		st.Reason = "sondeo del lock no disponible: " + probeErr.Error()
	}
	return st
}

// ventanaStatus resuelve la ventana activa efectiva (A3): flag --window o
// config status.active_window (compartido por status one-shot y --live).
func ventanaStatus(opts StatusOptions, cfg config.Config) time.Duration {
	if opts.Window > 0 {
		return opts.Window
	}
	return cfg.Status.ActiveWindow.D()
}

// evalEstadoInRead aplica C1 sobre UNA muestra (función pura, testeable):
//   - daemon muerto → UNKNOWN daemon_not_running (sin daemon vivo NINGUNA
//     lectura muestra OK eterno, §1.5);
//   - muestra más vieja que stale_after → UNKNOWN stale;
//   - si no, el estado persistido se conserva (la historia no se reescribe).
//
// El resultado es model.EstadoConMotivo: el estado de lectura NUNCA sale sin
// motivo (imposible por construcción; req 1 del hito). Regla de presentación
// del motivo (unificación de caminos): un motivo GLOBAL de lectura
// (daemon_not_running/stale) anula la confianza de la muestra — jamás se
// presenta el estado persistido — pero NO BORRA la información del motivo
// específico persistido (A1): si la muestra ya era UNKNOWN por una causa
// propia (schema_drift, schema_unverified, …), esa causa preserva como
// SECUNDARIA en el motivo compuesto ("daemon_not_running + schema_drift"),
// igual que en el camino frío. Una muestra persistida que no reconstruye un
// par válido (p. ej. estado sin motivo en el buffer) NO se presenta como OK:
// degrada a UNKNOWN stale (honestidad, §1.5).
func evalEstadoInRead(persistedEstado, persistedReason string, lastSampleMS, nowMS int64, staleAfter time.Duration, daemonRunning bool) model.EstadoConMotivo {
	// Solo un motivo de UNKNOWN persistido es "motivo específico" que merece
	// preservarse (un motivo de OK como "actividad" no se compone).
	secondary := model.StatusReason("")
	if r := model.StatusReason(persistedReason); r.IsUnknownReason() {
		secondary = r
	}
	if !daemonRunning {
		return model.UnknownMotivado(model.ReasonDaemonNotRunning).ConSecundaria(secondary)
	}
	if lastSampleMS <= 0 || nowMS-lastSampleMS > staleAfter.Milliseconds() {
		return model.UnknownMotivado(model.ReasonStale).ConSecundaria(secondary)
	}
	if par, err := model.EstadoConMotivoPersistido(persistedEstado, persistedReason); err == nil {
		return par
	}
	// Muestra persistida que viola el par (estado sin motivo u otra
	// corrupción): no es evaluable (§1.5: el estado sin motivo no es una
	// muestra válida) → UNKNOWN stale honesto, nunca un estado "sin motivo".
	return model.UnknownMotivado(model.ReasonStale)
}

// ---------------------------------------------------------------- camino caliente

func runStatusHot(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, sal SaludDaemon, daemonSt DaemonStatus, window time.Duration, now time.Time) (int, *StatusView, error) {
	view, err := computeStatusHot(ctx, ps, cfg, opts, sal, daemonSt, window, now)
	if err != nil {
		return 1, nil, err // el store devuelve mensajes claros (versión futura, D2)
	}
	sal.LastSampleMS = view.LastSampleMS
	renderStatus(os.Stdout, view, opts, sal)
	if view.anyUnknown() {
		return 3, view, nil
	}
	return 0, view, nil
}

// computeStatusHot construye la vista del camino caliente SIN renderizar.
// Es el corazón compartido por `status` one-shot y CADA ciclo del --live
// (punto 4: la vista en vivo REFRESCA esta vista — reutilización, jamás una
// segunda lógica de evaluación). Req 7 del punto 4 vive aquí: la conexión
// readonly se ABRE, LEE y CIERRA dentro de la llamada — jamás se sostiene
// entre ciclos (D5: el daemon escribe en paralelo y sus checkpoints del WAL
// de 60 s no pueden quedar bloqueados por un lector persistente).
func computeStatusHot(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, sal SaludDaemon, daemonSt DaemonStatus, window time.Duration, now time.Time) (*StatusView, error) {
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	views, err := st.LoadAgentViews(ctx)
	if err != nil {
		return nil, err
	}
	totals, err := st.WindowTotalsByAgent(ctx, now.Add(-window).UnixMilli())
	if err != nil {
		return nil, err
	}
	// agent_locations (v1.6, LOCAL-ONLY): nombre legible + ubicación por
	// agente. Buffer "1.2" sin migrar → mapa vacío (LoadAgentLocations es
	// tolerante): la presentación degrada a "(desconocida)" sin error.
	locations, err := st.LoadAgentLocations(ctx)
	if err != nil {
		return nil, err
	}

	view := &StatusView{
		ContractVersion: ContractVersion,
		GeneratedAtMS:   now.UnixMilli(),
		WindowMS:        window.Milliseconds(),
		Daemon:          daemonSt,
	}
	view.Summary.ByEstado = map[string]int{}

	windowStart := now.Add(-window).UnixMilli()
	viewOf := map[string]store.AgentView{}
	byID := map[string]*AgentStatus{}
	all := make([]*AgentStatus, 0, len(views))
	newest := int64(0)
	for i := range views {
		v := views[i]
		if v.SampleTS > newest {
			newest = v.SampleTS
		}
		viewOf[v.AgentID] = v
		a := &AgentStatus{
			AgentID:      v.AgentID,
			Harness:      v.Harness,
			ProjectHash:  v.ProjectHash,
			LastSampleMS: v.SampleTS,
			LastSeenMS:   v.LastSeen,
		}
		// C1 en lectura: "daemon muerto" SOLO se afirma con un sondeo
		// CONCLUYENTE. Con el sondeo no disponible (ProbeErr, permisos/IO
		// en el lockfile) no se aplica daemon_not_running — decide la
		// frescura de la muestra (UNKNOWN stale si venció stale_after),
		// el MISMO criterio que doctor reporta (unificación también en el
		// camino de error).
		daemonVivo := daemonSt.Running
		if sal.ProbeErr != nil {
			daemonVivo = true
		}
		par := evalEstadoInRead(v.SampleEstado, v.SampleReason, v.SampleTS, now.UnixMilli(), cfg.Thresholds.StaleAfter.D(), daemonVivo)
		a.Estado, a.Reason = string(par.Estado()), par.Motivo()
		// Encargo 8 (req 6): si la re-evaluación en lectura DEGRADÓ la muestra
		// a UNKNOWN (daemon_not_running/stale) pero la muestra persistida
		// traía un estado válido del contrato, la tabla añade ese ÚLTIMO
		// ESTADO CONOCIDO atenuado con su edad. El par solo sale tal cual
		// cuando la lectura es confiable (fresco + daemon vivo): todo
		// UNKNOWN con un persistido no-UNKNOWN ES una degradación de lectura.
		if par.Estado() == model.EstadoUnknown && v.HasSample && model.Estado(v.SampleEstado) != model.EstadoUnknown {
			a.PrevEstado = v.SampleEstado
		}
		if v.HasSample {
			a.Confidence = v.SampleConfidence
			a.Model = v.SampleModel
			// Encargo 9: los acumulados de la sesión viven en los attrs de la
			// última muestra — contexto para la columna TOKENS cuando la
			// ventana es 0 (buffer congelado, sin rollup en la ventana).
			a.TokensTotalIn, a.TokensTotalOut = attrsTotales(v.SampleAttrsJSON)
		}
		if t, ok := totals[v.AgentID]; ok {
			a.TokensWindow = t.Tokens()
			a.CostWindow = t.Cost
			a.HasCost = t.HasCost
		}
		if loc, ok := locations[v.AgentID]; ok {
			applyLocation(a, loc.WorkingDirectory, loc.DisplayName, opts.WithPaths)
		}
		byID[v.AgentID] = a
		all = append(all, a)
	}

	// Anidar hijos bajo su padre (D6/X2); un hijo con padre colgante (no en el
	// inventario) se presenta como raíz — la relación solo se declara con
	// padre verificado (frontera del parser).
	var roots []*AgentStatus
	for _, a := range all {
		if parent, ok := byID[viewOf[a.AgentID].ParentAgentID]; ok {
			parent.Children = append(parent.Children, a)
		} else {
			roots = append(roots, a)
		}
	}

	// Visibilidad: raíces activas dentro de la ventana (A3) o todas con --all;
	// filtros de presentación. Los hijos siguen al padre.
	var shown []*AgentStatus
	noSamples := 0
	for _, r := range roots {
		v := viewOf[r.AgentID]
		active := opts.All || v.LastSeen >= windowStart || v.SampleTS >= windowStart
		if !active {
			continue
		}
		if v.SampleTS <= 0 {
			// Agente registrado sin NINGUNA muestra: no es evaluable aún (§1.5:
			// el estado sin motivo no es una muestra válida) — se informa en el
			// resumen, jamás se inventa un estado.
			noSamples++
			if !opts.All {
				continue
			}
		}
		if !statusFilterMatch(opts, r) {
			continue
		}
		// Hijos visibles: todos con --all; en la ventana activa si no.
		var visible []*AgentStatus
		for _, ch := range r.Children {
			cv := viewOf[ch.AgentID]
			childActive := opts.All || cv.LastSeen >= windowStart
			if !childActive || !statusFilterMatch(opts, ch) {
				continue
			}
			visible = append(visible, ch)
		}
		r.Children = visible
		shown = append(shown, r)
	}

	view.Agents = shown
	view.LastSampleMS = newest
	fillSummary(view, shown, noSamples)
	return view, nil
}

// statusFilterMatch aplica los filtros de presentación (harness/estado/agent)
// sobre una fila (raíz o hija).
func statusFilterMatch(opts StatusOptions, a *AgentStatus) bool {
	if opts.Harness != "" && a.Harness != opts.Harness {
		return false
	}
	if opts.Estado != "" && !strings.EqualFold(a.Estado, opts.Estado) {
		return false
	}
	if opts.Agent != "" && !strings.Contains(a.AgentID, opts.Agent) {
		return false
	}
	return true
}

// fillSummary agrega el resumen (X2: el conteo es de SESIONES RAÍZ; el
// consumo suma raíces + hijos mostrados — los subagentes consumen por sí).
func fillSummary(view *StatusView, shown []*AgentStatus, noSamples int) {
	s := &view.Summary
	s.NoSamples = noSamples
	s.ByEstado = map[string]int{}
	for _, r := range shown {
		s.Agents++
		s.ByEstado[r.Estado]++
		s.Tokens += r.TokensWindow
		if r.HasCost {
			s.Cost += r.CostWindow
			s.HasCost = true
		}
		for _, ch := range r.Children {
			s.Children++
			s.ByEstado[ch.Estado]++
			s.Tokens += ch.TokensWindow
			if ch.HasCost {
				s.Cost += ch.CostWindow
				s.HasCost = true
			}
		}
	}
	for _, e := range model.Estados() {
		if _, ok := s.ByEstado[string(e)]; !ok {
			s.ByEstado[string(e)] = 0
		}
	}
}

// ---------------------------------------------------------------- camino frío

// runStatusCold: sin buffer (A4/§13). Barrido one-shot EN-PROCESO con aviso
// explícito y tope de config; los agentes encontrados salen con UNKNOWN
// daemon_not_running (sin daemon vivo no hay lectura confiable, C1) + lo que
// el barrido encuentra. NADA se escribe: ni buffer, ni cursors.
func runStatusCold(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, sal SaludDaemon, daemonSt DaemonStatus, window time.Duration, now time.Time, stderr io.Writer) (int, *StatusView, error) {
	fmt.Fprintf(stderr, "camino frío: no hay buffer — escaneando fuentes de los harnesses (sin persistir nada; tope %s, objetivo §13 < 30 s)...\n", humanDur(cfg.Status.ColdScanTimeout.D()))
	cold, err := daemon.ColdScan(ctx, daemon.ColdOptions{Paths: &ps, Config: &cfg})
	if err != nil {
		return 1, nil, err
	}

	view := &StatusView{
		ContractVersion: ContractVersion,
		GeneratedAtMS:   now.UnixMilli(),
		ColdPath:        true,
		WindowMS:        window.Milliseconds(),
		Daemon:          daemonSt,
	}
	view.Summary.ByEstado = map[string]int{}

	byID := map[string]*AgentStatus{}
	var roots []*AgentStatus
	noSamples := 0
	newest := int64(0)
	for _, h := range cold.Harnesses {
		if strings.Contains(h.Harness, ".yaml") || strings.Contains(h.Harness, "manifests.d") {
			fmt.Fprintf(stderr, "aviso: %s inválido — harness deshabilitado: %s\n", h.Harness, strings.Join(h.Errors, "; "))
			continue
		}
		if len(h.Roots) == 0 && len(h.Samples) == 0 {
			continue
		}
		if h.SourceUnreadable {
			fmt.Fprintf(stderr, "aviso: fuente de %s ilegible: %s\n", h.Harness, h.UnreadableDetail)
		}
		for _, s := range h.Samples {
			if s.Ts > newest {
				newest = s.Ts
			}
			// C1: sin daemon vivo — estado UNKNOWN daemon_not_running
			// (construcción imposible sin motivo, req 1 del hito).
			par := model.UnknownMotivado(model.ReasonDaemonNotRunning)
			if h.SchemaIssue != "" {
				// A1: el shape no matchea fixtures conocidos — el motivo
				// específico preserva como SECUNDARIO en el compuesto (la
				// regla es la MISMA que en el camino caliente, ConSecundaria):
				// el estado de presentación sigue siendo daemon_not_running
				// (sin daemon vivo NINGUNA lectura muestra OK eterno, C1).
				par = par.ConSecundaria(h.SchemaIssue)
			}
			a := &AgentStatus{
				AgentID:      s.AgentID,
				Harness:      h.Harness,
				Estado:       string(par.Estado()),
				Reason:       par.Motivo(),
				Confidence:   string(s.Confidence),
				Model:        s.Model,
				LastSampleMS: s.Ts,
				LastSeenMS:   s.Ts,
			}
			if s.Tokens != nil {
				a.TokensWindow = *s.Tokens // acumulado de la sesión (no hay rollup aún)
			}
			// Encargo 9: el camino frío comparte la semántica del --json —
			// los acumulados de la sesión están en los attrs de la muestra.
			a.TokensTotalIn, a.TokensTotalOut = attrsTotalesDe(s.Attrs)
			if c, ok := s.Attrs["cost_usd"].(float64); ok {
				a.CostWindow = c
				a.HasCost = true
			}
			byID[s.AgentID] = a
		}
		// Locations del barrido frío (v1.6): en memoria del propio barrido
		// (el camino frío NO persiste nada, A4) — presentación local igual
		// que en el camino caliente.
		for _, loc := range h.Locations {
			if a, ok := byID[loc.AgentID]; ok {
				applyLocation(a, loc.WorkingDirectory, loc.DisplayName, opts.WithPaths)
			}
		}
		// Anidamiento (D6/X2) con padre VERIFICADO del barrido; los registros
		// sin muestra no son evaluables (§1.5) — conteo honesto, sin estado.
		parentOf := map[string]string{}
		for _, ag := range h.Agents {
			parentOf[ag.AgentID] = ag.ParentAgentID
		}
		for _, ag := range h.Agents {
			a, ok := byID[ag.AgentID]
			if !ok {
				noSamples++
				continue
			}
			if parentID := parentOf[ag.AgentID]; parentID != "" {
				if parent, ok := byID[parentID]; ok {
					parent.Children = append(parent.Children, a)
					continue
				}
			}
			roots = append(roots, a)
		}
	}

	var shown []*AgentStatus
	for _, r := range roots {
		if !statusFilterMatch(opts, r) {
			continue
		}
		var visible []*AgentStatus
		for _, ch := range r.Children {
			if statusFilterMatch(opts, ch) {
				visible = append(visible, ch)
			}
		}
		r.Children = visible
		shown = append(shown, r)
	}
	view.Agents = shown
	view.LastSampleMS = newest
	sal.LastSampleMS = newest
	fillSummary(view, shown, noSamples)

	if cold.TimedOut {
		fmt.Fprintln(stderr, "aviso: el barrido frío alcanzó el tope de tiempo (config status.cold_scan_timeout): el resultado es PARCIAL (A4/§13)")
	}

	if len(shown) == 0 && cold.InstalledCount() == 0 {
		// Sin buffer y sin nada que escanear: mensaje claro (nunca stacktrace).
		fmt.Fprintln(os.Stdout, "no hay buffer y no se encontraron datos de harnesses: corre `mirlum watch` primero (crea el buffer y arranca el daemon)")
		return 3, view, nil
	}

	renderStatus(os.Stdout, view, opts, sal)
	return 3, view, nil // todo el camino frío es UNKNOWN daemon_not_running (C1)
}

// applyLocation aplica UNA ubicación (v1.6, LOCAL-ONLY) a una fila: el
// display_name SIEMPRE (es compartible: basename + id corto); la ruta en
// claro queda en WorkDir (la tabla local la muestra) y en
// WorkingDirectory (JSON) SOLO con --with-paths — un JSON compartido sin
// rutas es el default (§7 v1.6).
func applyLocation(a *AgentStatus, dir, displayName string, withPaths bool) {
	if dir != "" {
		a.WorkDir = dir
		if withPaths {
			a.WorkingDirectory = dir
		}
	}
	if displayName != "" {
		a.DisplayName = displayName
	}
}

// ---------------------------------------------------------------- render

func renderStatus(w *os.File, view *StatusView, opts StatusOptions, sal SaludDaemon) {
	if opts.JSON {
		renderStatusJSON(w, view)
		return
	}
	renderStatusTable(w, view, sal)
}

func renderStatusJSON(w *os.File, view *StatusView) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(view)
}

func renderStatusTable(w *os.File, view *StatusView, sal SaludDaemon) {
	// Ancho de la terminal (Encargo 8, req 2): si hay consola medible, la
	// tabla se RECORTA a ese ancho (UBICACIÓN/SESIÓN ceden; estado/motivo/
	// CONF nunca); en pipe no se mide → sin tope (el script recibe la fila
	// completa — el recorte es presentación de terminal).
	ancho := 0
	if aw, _, ok := terminalSize(w); ok {
		ancho = aw
	}
	renderStatusTableAncho(w, view, sal, ancho)
}

// renderStatusTableAncho es el render one-shot con el ancho INYECTADO (los
// tests no tienen consola medible; en producción renderStatusTable mide el
// TTY). Con ancho > 0 la MISMA regla del frame del --live (Encargo 8, req 2)
// alcanza a cabecera y resumen: toda línea del render mide ≤ ancho.
func renderStatusTableAncho(w io.Writer, view *StatusView, sal SaludDaemon, ancho int) {
	// Cabecera (req 3): la MISMA salud del daemon que doctor evalúa
	// (SaludDaemon — salud.go: una sola lógica, no dos).
	fmt.Fprintln(w, línea(fmt.Sprintf(
		"mirlum status — ventana %s — %s", humanDur(time.Duration(view.WindowMS)*time.Millisecond), sal.TextoCabecera()), ancho))
	var rb strings.Builder
	resumenStatus(&rb, view)
	for _, l := range strings.Split(strings.TrimRight(rb.String(), "\n"), "\n") {
		fmt.Fprintln(w, línea(l, ancho))
	}
	buildStatusTable(view, sal, nil, ancho).render(w)
}

// resumenStatus escribe el bloque de resumen tras la línea de título
// (compartido por `status` one-shot y el frame de cada ciclo del --live,
// punto 4: una sola lógica de presentación — reutilización, no duplicación).
func resumenStatus(w io.Writer, view *StatusView) {
	s := &view.Summary
	parts := make([]string, 0, 4)
	for _, e := range model.Estados() {
		if n := s.ByEstado[string(e)]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", string(e), n))
		}
	}
	if parts == nil {
		parts = []string{"(sin agentes en la ventana)"}
	}
	fmt.Fprintf(w, "%d agentes (raíz)%s — por estado: %s\n", s.Agents, childSuffix(s.Children), strings.Join(parts, " · "))
	if s.HasCost {
		fmt.Fprintf(w, "tokens ventana: %s — costo ventana: %s\n", humanTokens(s.Tokens), humanMoney(s.Cost))
	} else {
		fmt.Fprintf(w, "tokens ventana: %s\n", humanTokens(s.Tokens))
	}
	if view.ColdPath {
		fmt.Fprintln(w, "(camino frío: datos de un barrido one-shot, SIN daemon vivo — todos los estados son UNKNOWN daemon_not_running, C1)")
	}
	if s.NoSamples > 0 {
		fmt.Fprintln(w, fmt.Sprintf("(%d agente(s) registrado(s) sin muestras aún: sin estado evaluable, §1.5)", s.NoSamples))
	}
	fmt.Fprintln(w)
}

// buildStatusTable construye la tabla de filas (compartida por `status`
// one-shot y el frame del --live, punto 4). `cambios` != nil resalta (req 5
// del punto 4) las filas cuyo agent_id cambió desde el refresco anterior —
// SOLO con color (colorEnabled, mecánica única del punto 2); la columna
// ESTADO conserva su color por estado dentro de la fila resaltada.
//
// `ancho` (Encargo 8, req 2): > 0 recorta cada fila a ese ancho con la regla
// de cedencia clara — UBICACIÓN y SESIÓN (y MODELO/TOKENS si hiciera falta)
// son las FLEXIBLES; ESTADO/MOTIVO/CONF NUNCA se recortan (el contrato de
// estados §1.5 sale siempre completo). 0 = sin tope (pipe: sin consola
// conocida, la fila va completa).
func buildStatusTable(view *StatusView, sal SaludDaemon, cambios map[string]bool, ancho int) *table {
	nowMS := view.GeneratedAtMS
	// MOTIVO/CONF (req 2): el motivo del estado y la confianza van JUNTOS al
	// estado en la tabla. Columna compacta: el motivo se trunca con "…" y la
	// versión COMPLETA está en --json (reason/confidence, campos completos).
	//
	// UBICACIÓN/SESIÓN (v1.6, punto 3; renombrada en el Encargo 8, req 4): la
	// columna críptica RAÍZ-hash se REEMPLAZA por UBICACIÓN (ruta del
	// directorio con ~ para el home — la tabla local puede mostrar la ruta:
	// es el disco del usuario, §5 v1.6) y SESIÓN lleva el nombre legible
	// (carpeta del proyecto + id corto de sesión; fallback al id nativo
	// truncado si no hay agent_locations aún). "SESIÓN" y no "AGENTE"
	// (Encargo 8, req 4): lo que lista la tabla son SESIONES de harnesses —
	// cada una una fila (identidad v1, Encargo 7) — no definiciones de
	// agentes. El --json no cambia (usa display_name).
	home, _ := os.UserHomeDir()
	t := newTable("SESIÓN", "HARNESS", "ESTADO", "MOTIVO", "CONF", "MODELO", "TOKENS", "COSTO", "UBICACIÓN", "ÚLTIMA MUESTRA")
	t.setColorFn(2, colorEstadoCelda)
	if ancho > 0 {
		// Regla de cedencia (Encargo 8, req 2). (1) FLEXIBLES, en orden:
		// UBICACIÓN primero (ruta auxiliar), luego MODELO y TOKENS
		// (contexto), ÚLTIMA MUESTRA (edad compacta) y SESIÓN al final (la
		// identidad de la fila es lo último en ceder). ESTADO/MOTIVO/CONF
		// no están en la lista: nunca ceden. (2) Descartables de derecha a
		// izquierda (índices DESCENDENTES: cada baja solo afecta a columnas
		// a su derecha), jamás las protegidas: ÚLTIMA, UBICACIÓN, COSTO,
		// TOKENS, MODELO, HARNESS.
		t.setMaxWidth(ancho,
			[]flexCol{
				{8, 9}, // UBICACIÓN (mínimo = su cabecera)
				{5, 6}, // MODELO
				{6, 6}, // TOKENS
				{9, 6}, // ÚLTIMA MUESTRA (la edad compacta "40s"/"19.9h")
				{0, 8}, // SESIÓN: la identidad, lo último en ceder
			},
			[]int{9, 8, 7, 6, 5, 1},
		)
	}
	// Orden de las filas (raíces + hijos anidados, X2/D6) para el resaltado
	// por fila del --live (rowPaint consulta ids por índice al renderizar).
	ids := make([]string, 0, len(view.Agents))
	if len(cambios) > 0 && colorEnabled() {
		t.setRowPaint(func(i int, c string) string {
			if i < len(ids) && cambios[ids[i]] {
				return ansiBold + c + ansiReset
			}
			return c
		})
	}
	cell := func(a *AgentStatus) []string {
		sesion := a.DisplayName
		if sesion == "" {
			sesion = truncate(nativeID(a.AgentID), 28) // sin location aún: id nativo (frontera previa)
		}
		ubic := "(desconocida)"
		if a.WorkDir != "" {
			ubic = truncate(agentloc.ShortHome(a.WorkDir, home), 38)
		}
		// Último estado conocido (Encargo 8, req 6): "UNKNOWN (OK hace 20 h)"
		// — la parte entre paréntesis se pinta ATENUADA (colorEstadoCelda).
		estado := a.Estado
		if a.PrevEstado != "" {
			estado = fmt.Sprintf("%s (%s %s)", a.Estado, a.PrevEstado, humanAgo(a.LastSampleMS, nowMS))
		}
		return []string{
			truncate(sesion, 30), a.Harness, estado,
			truncate(a.Reason, 20), confTexto(a.Confidence), truncate(a.Model, 22),
			tokensCell(a), costCell(a), ubic,
			humanEdadCorta(a.LastSampleMS, nowMS),
		}
	}
	row := func(a *AgentStatus, celdaAgente string) {
		ids = append(ids, a.AgentID)
		c := cell(a)
		if celdaAgente != "" {
			c[0] = celdaAgente
		}
		t.row(c...)
	}
	for _, a := range view.Agents {
		row(a, "")
		for _, ch := range a.Children {
			if ch.DisplayName == "" {
				row(ch, "└─ "+truncate(nativeID(ch.AgentID), 26))
			} else {
				row(ch, "└─ "+truncate(ch.DisplayName, 28))
			}
		}
	}
	return t
}

// confTexto presenta la confianza en la tabla (Encargo 8, req 5): la palabra
// COMPLETA — 'medido'/'estimado', no 'med'/'est' (la abreviatura se leía
// como "medio"; la tabla tiene espacio y el --json ya traía la palabra
// completa, que no cambia). Vacía → "-".
func confTexto(c string) string {
	switch c {
	case string(model.ConfidenceMeasured):
		return "medido"
	case string(model.ConfidenceEstimated):
		return "estimado"
	default:
		return "-"
	}
}

// nativeID extrae el id nativo del agent_id '<harness>:<fuente-segura>:<id>'
// (C4: la fuente-segura es hasheada; para la tabla basta el id nativo).
// v1.6: solo FALLBACK cuando el agente aún no tiene agent_locations.
func nativeID(agentID string) string {
	if i := strings.LastIndexByte(agentID, ':'); i >= 0 {
		return agentID[i+1:]
	}
	return agentID
}

func costCell(a *AgentStatus) string {
	if !a.HasCost {
		return "-"
	}
	return humanMoney(a.CostWindow)
}

// ---------------------------------------------------------------- Encargo 9

// tokensCell es la columna TOKENS (Encargo 9 — distinguir "0 nuevos" de
// "0 en la vida"; la tabla es COMPARTIDA por `status` y el frame del --live,
// punto 4, así que el fix llega a ambos):
//
//   - tokens_window > 0 → la ventana es lo relevante (como hoy, sin cambios);
//   - tokens_window == 0 y la sesión tiene acumulado en sus attrs →
//     "0 (total <acumulado>)" — el mismo formato compacto de la tabla:
//     "0 nuevos" en la ventana NO se confunde con una sesión que nunca
//     consumió (buffer congelado sin rollup en la ventana, Encargo 9);
//   - tokens_window == 0 sin acumulado o acumulado REAL 0 → "0" sin sufijo.
//     La distinción 0-medido vs sin-datos NO se inventa aquí: la cubre el
//     MOTIVO del estado (§1.5: la muestra persiste su causa) y el --json
//     (tokens_total_in/out presentes = medido, incluido 0; ausentes = sin
//     datos).
func tokensCell(a *AgentStatus) string {
	if a.TokensWindow != 0 {
		return humanTokens(a.TokensWindow)
	}
	if tot := totalTokensDe(a); tot != nil && *tot > 0 {
		return fmt.Sprintf("0 (total %s)", humanTokens(*tot))
	}
	return "0"
}

// totalTokensDe suma los acumulados PRESENTES de la fila (nil = la última
// muestra no trajo ninguno; un desglose parcial suma lo que haya).
func totalTokensDe(a *AgentStatus) *int64 {
	switch {
	case a.TokensTotalIn != nil && a.TokensTotalOut != nil:
		t := *a.TokensTotalIn + *a.TokensTotalOut
		return &t
	case a.TokensTotalIn != nil:
		t := *a.TokensTotalIn
		return &t
	case a.TokensTotalOut != nil:
		t := *a.TokensTotalOut
		return &t
	default:
		return nil
	}
}

// attrsTotales extrae los acumulados de la sesión (attrs.tokens_input/_output)
// desde el attrs JSON de la última muestra (§5: attrs = solo-métricas con los
// ACUMULADOS del harness). nil = la muestra no trajo el acumulado.
func attrsTotales(attrsJSON string) (*int64, *int64) {
	return attrsTotalesDe(store.ParseAttrsJSON(attrsJSON))
}

// attrsTotalesDe es la variante sobre el mapa ya decodificado (camino frío).
func attrsTotalesDe(attrs map[string]any) (*int64, *int64) {
	if attrs == nil {
		return nil, nil
	}
	var in, out *int64
	if v, ok := numDeAttrs(attrs, "tokens_input"); ok {
		in = &v
	}
	if v, ok := numDeAttrs(attrs, "tokens_output"); ok {
		out = &v
	}
	return in, out
}

// numDeAttrs extrae un número entero de attrs (los attrs JSON decodifican a
// float64; los caminos en memoria pueden traer int/int64).
func numDeAttrs(m map[string]any, k string) (int64, bool) {
	switch v := m[k].(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	default:
		return 0, false
	}
}

func childSuffix(children int) string {
	if children > 0 {
		return fmt.Sprintf(" (+%d hijos anidados)", children)
	}
	return ""
}
