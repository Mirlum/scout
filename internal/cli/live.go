package cli

// `mirlum status --live` (v1.6, punto 4 del encargo): la VISTA EN VIVO.
//
// Prescripción del propietario, aplicada tal cual:
//
//   - Nombre `--live` (NUNCA `--watch`, que designa al daemon). Refresco
//     LOCAL: sin red, sin loopback — cada ciclo construye la MISMA vista del
//     camino caliente (computeStatusHot, status.go) leyendo el buffer en
//     ModeReadOnly.
//   - `--interval`: default 2 s, mínimo 500 ms. Decisión DOCUMENTADA: los
//     valores menores se RECALCAN a 500 ms con aviso en stderr
//     (resolverInterval) — el tope es lo que protege al buffer; un error
//     rompería la invocación sin beneficio de protección.
//   - Con terminal: pantalla alterna + refresco por cursor-home/clear-below
//     (JAMÁS \x1b[2J); al salir con Ctrl+C la terminal se RESTAURA en las
//     3 plataformas (liveScreen; Windows vía el mecanismo VT del punto 2).
//   - Sin terminal (pipe) o con --json: UNA línea por CAMBIO (delta), no por
//     tick; con --json, un objeto JSON por línea (JSONL).
//   - Las filas que cambiaron se resaltan (con color si colorEnabled()) y
//     debajo va el registro de eventos: 'hace 4 s: ses_db… pasó a WARNING'
//     (máx 8 líneas, más reciente arriba), alimentado por las DELTAS entre
//     la vista anterior y la nueva — TODO in-memory (req 8: el --live jamás
//     escribe al buffer ni al datadir).
//   - Cabecera con la salud del daemon (SaludDaemon/TextoCabecera del punto
//     1, sondeada FRESCA en cada ciclo): si el daemon cae entre refrescos,
//     el ciclo siguiente lo muestra; si la lectura falla, el frame REDIBUJA
//     los últimos datos (lv.prev) con el aviso encima — los datos viejos
//     quedan visibles con su edad (decisión documentada en DESIGN.md).
//   - Req 7: en cada ciclo la conexión readonly se ABRE, LEE y CIERRA
//     (dentro de computeStatusHot) — nada sostenido entre ciclos; los
//     checkpoints del WAL del daemon (60 s) no quedan bloqueados (D5).
//
// Fuera de alcance (post-hito): la interacción por teclado; el --live es
// solo lectura + Ctrl+C. Es LECTOR puro: sin buffer devuelve un error claro
// pidiendo `mirlum watch` (nunca dispara el barrido frío — test de
// reposo del encargo).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/paths"
)

// Defaults y topes del --live (prescripción del punto 4).
const (
	liveIntervalDefault = 2 * time.Second
	liveIntervalMin     = 500 * time.Millisecond
	liveMaxEventos      = 8 // líneas del registro de eventos en pantalla
)

// Defaults del frame cuando la terminal no se puede medir (Encargo 8,
// req 7: "el recorte con pipe usa un ancho default razonable"): 120
// columnas es el default del encargo; 24 filas, el mínimo histórico de una
// terminal. En producción la medida real (tamTerminalDe) es el camino
// normal — los defaults son para tests y consolas exóticas.
const (
	liveAnchoDefault = 120
	liveAltoDefault  = 24
)

// errInterrumpido marca la salida por Ctrl+C/SIGTERM: salida LIMPIA (exit 0)
// con la terminal restaurada (el restore corre en el defer de runStatusLive).
var errInterrumpido = errors.New("live: interrumpido")

// resolverInterval aplica la prescripción del punto 4: default 2 s, mínimo
// 500 ms. Decisión documentada: valores menores se recalcan con aviso (no
// error) — un script que pida 100 ms sigue obteniendo la vista, sin un
// refresco que martillee el buffer.
func resolverInterval(raw string, stderr io.Writer) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return liveIntervalDefault, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("--interval %q no es una duración (p. ej. 2s, 1500ms): %w", raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("--interval %q debe ser positivo (p. ej. 2s)", raw)
	}
	if d < liveIntervalMin {
		fmt.Fprintf(stderr, "aviso: --interval %s es menor que el mínimo %s — se recalca a %s\n", humanDur(d), humanDur(liveIntervalMin), humanDur(liveIntervalMin))
		d = liveIntervalMin
	}
	return d, nil
}

// ---------------------------------------------------------------- deltas

// eventoVivo es UNA transición detectada entre dos ciclos (req 8): la
// entrada del registro de eventos en pantalla y la línea del modo delta.
// Vive SOLO en memoria — el --live jamás escribe al buffer ni al datadir.
type eventoVivo struct {
	AtMS        int64  `json:"ts_ms"`
	Tipo        string `json:"tipo"` // "estado" (contrato §1.5) | "daemon"
	AgenteID    string `json:"agent_id,omitempty"`
	Harness     string `json:"harness,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	De          string `json:"from,omitempty"`
	A           string `json:"to"`
	Motivo      string `json:"reason,omitempty"`
	// ContractVersion (paso 2, RF-0.11/RNF-08): versión del contrato de
	// salida --json. Cada evento de --live --json la lleva para que cada
	// línea del stream quede autodescriptiva. Al FINAL para no alterar el
	// orden de las claves existentes.
	ContractVersion string `json:"contract_version"`
}

// texto redacta el evento ('hace 4 s: ses_db… pasó a WARNING', req 5) — el
// MISMO texto sirve al registro en pantalla y a las líneas del modo delta.
func (e eventoVivo) texto(nowMS int64) string {
	cuando := humanAgo(e.AtMS, nowMS)
	if e.Tipo == "daemon" {
		return fmt.Sprintf("%s: el daemon pasó a %s", cuando, e.A)
	}
	nombre := e.DisplayName
	if nombre == "" {
		nombre = truncate(nativeID(e.AgenteID), 28)
	}
	return fmt.Sprintf("%s: %s pasó a %s", cuando, nombre, colorEstado(e.A))
}

// difEstados compara la vista anterior con la nueva (req 8): UN evento por
// transición de estado/motivo (§1.5) de un agente presente en AMBAS vistas.
// Los agentes que entran o salen de la ventana activa NO son transiciones
// (el --window es un filtro de presentación, no un estado del agente); los
// tokens/costo se refrescan en la tabla sin ser eventos (el delta es de
// ESTADO — 'una línea por cambio', req 4/5).
func difEstados(prev, cur *StatusView) []eventoVivo {
	if prev == nil || cur == nil {
		return nil
	}
	planas := func(v *StatusView) map[string]*AgentStatus {
		m := map[string]*AgentStatus{}
		var walk func(as []*AgentStatus)
		walk = func(as []*AgentStatus) {
			for _, a := range as {
				m[a.AgentID] = a
				walk(a.Children)
			}
		}
		walk(v.Agents)
		return m
	}
	antes, ahora := planas(prev), planas(cur)
	var out []eventoVivo
	for id, a := range ahora {
		b, ok := antes[id]
		if !ok {
			continue
		}
		if b.Estado != a.Estado || b.Reason != a.Reason {
			out = append(out, eventoVivo{
				ContractVersion: ContractVersion,
				AtMS:            cur.GeneratedAtMS,
				Tipo:            "estado",
				AgenteID:        a.AgentID,
				Harness:         a.Harness,
				DisplayName:     a.DisplayName,
				De:              b.Estado,
				A:               a.Estado,
				Motivo:          a.Reason,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AgenteID < out[j].AgenteID })
	return out
}

// difSalud detecta el cambio de salud del daemon entre ciclos (req 6): el
// daemon que cae entre refrescos aparece como evento en el ciclo siguiente
// ('el daemon pasó a no corriendo (…)').
func difSalud(prev string, sal SaludDaemon) (eventoVivo, bool) {
	cur := sal.lockResumen()
	if prev != "" && prev != cur {
		return eventoVivo{ContractVersion: ContractVersion, AtMS: sal.NowMS, Tipo: "daemon", De: prev, A: cur}, true
	}
	return eventoVivo{}, false
}

// ---------------------------------------------------------------- estado

// liveVista es el estado del --live entre ciclos (todo in-memory; req 8).
type liveVista struct {
	ps       paths.PathSet
	cfg      config.Config
	opts     StatusOptions
	window   time.Duration
	interval time.Duration
	out      io.Writer   // modo delta (pipe/JSONL)
	errw     io.Writer   // avisos (stderr)
	screen   *liveScreen // nil = modo delta (pipe, --json, consola sin VT)
	// tam (Encargo 8, req 2): lector del tamaño de la terminal para el
	// frame — nil = defaults 120×24 (tests); en producción lo arma
	// tamTerminalDe y mide en CADA llamada (la terminal puede cambiar).
	tam       func() (int, int)
	now       func() time.Time
	prev      *StatusView
	prevSalud string
	ultSal    SaludDaemon // el sondeo del último ciclo (fresco, req 6)
	// supervisión (Encargo 6, req 4/5): sondeada UNA vez al entrar (el
	// estado no cambia en vivo) y reutilizada en cada ciclo — un subprocess
	// schtasks/systemctl por ciclo rompería el presupuesto de CPU (§9.4).
	supervision *SupervisionInfo
	ultimos     time.Time // instante de la última vista buena (edad de los datos)
	ultErr      string    // aviso vigente (lectura fallida; en pantalla)
	ultAviso    string    // último aviso EMITIDO a stderr (anti-spam, modo delta)
	eventos     []eventoVivo
}

// tamTerminal devuelve el (ancho, alto) con el que se presupuesta el frame:
// medido AHORA (la terminal puede redimensionarse entre ciclos, req 2);
// sin lector o sin consola medible → defaults del encargo.
func (lv *liveVista) tamTerminal() (int, int) {
	if lv.tam != nil {
		return lv.tam()
	}
	return liveAnchoDefault, liveAltoDefault
}

// tamTerminalDe arma el lector de tamaño para el frame del --live: mide el
// tamaño REAL de la consola en CADA llamada (GetConsoleScreenBufferInfo en
// Windows — x/sys/windows, ya transitiva; TIOCGWINSZ con syscall en POSIX,
// sin cgo). Sin consola medible: defaults 120×24 (req 7).
func tamTerminalDe(f *os.File) func() (int, int) {
	return func() (int, int) {
		if w, h, ok := terminalSize(f); ok {
			return w, h
		}
		return liveAnchoDefault, liveAltoDefault
	}
}

// ciclo ejecuta UN ciclo del --live: sondea la salud del daemon (fresca,
// req 6), construye la vista con la MISMA lógica del camino caliente
// (computeStatusHot: abre/lee/cierra la conexión readonly, req 7) y produce
// la salida del modo correspondiente. Un error de lectura NO mata la vista:
// se avisa y se REDIBUJAN los últimos datos con su edad (renderFrame con
// lv.prev y el aviso encima — decisión documentada en DESIGN.md).
func (lv *liveVista) ciclo(ctx context.Context) error {
	now := lv.now()
	sal, perr := sondearSaludDaemon(lv.ps, lv.cfg, now, 0, lv.supervision)
	daemonSt := daemonStatusDe(sal, perr)
	// El sal FRESCO de este ciclo alimenta la cabecera del frame AUNQUE la
	// lectura falle (req 6): sin esta asignación previa, el primer ciclo
	// fallido imprimiría el sondeo cero — "no corriendo (sin archivo de
	// lock)" — aunque el sondeo del MISMO ciclo haya concluido "vivo".
	lv.ultSal = sal
	view, err := computeStatusHot(ctx, lv.ps, lv.cfg, lv.opts, sal, daemonSt, lv.window, now)
	if err != nil {
		if lv.prev != nil {
			// La cabecera conserva la hora de la ÚLTIMA MUESTRA buena (el
			// sal fresco llega sin muestras: el sondeo del lock no las mira).
			sal.LastSampleMS = lv.prev.LastSampleMS
			lv.ultSal = sal
		}
		// El aviso lleva la edad AL PRINCIPIO: el frame recorta cada línea
		// al ancho de la terminal (Encargo 8, req 2) y en una consola
		// estrecha lo que puede perderse es el detalle del error, no lo
		// esencial (qué datos hay en pantalla y su edad).
		aviso := fmt.Sprintf("lectura del buffer falló — %s: %v", lv.edadDatos(now.UnixMilli()), err)
		lv.ultErr = aviso
		if lv.screen != nil {
			lv.renderFrame(now, lv.prev, nil) // redibuja los últimos datos con el aviso encima
		} else if aviso != lv.ultAviso {
			// Anti-spam en pipe: el aviso solo se emite cuando cambia.
			lv.ultAviso = aviso
			fmt.Fprintln(lv.errw, "live: "+aviso)
		}
		return nil
	}
	lv.ultErr = ""
	lv.ultAviso = ""

	evts := difEstados(lv.prev, view)
	sal.LastSampleMS = view.LastSampleMS
	if e, ok := difSalud(lv.prevSalud, sal); ok {
		evts = append(evts, e)
	}
	lv.ultSal = sal
	lv.prev = view
	lv.prevSalud = sal.lockResumen()
	lv.ultimos = now

	// Registro de eventos (req 5): más reciente ARRIBA, tope liveMaxEventos.
	if len(evts) > 0 {
		lv.eventos = append(evts, lv.eventos...)
		if len(lv.eventos) > liveMaxEventos {
			lv.eventos = lv.eventos[:liveMaxEventos]
		}
	}

	if lv.screen != nil {
		lv.renderFrame(now, view, evts)
	} else {
		for _, e := range evts {
			lv.escribirDelta(e)
		}
	}
	return nil
}

// edadDatos es la edad de los datos EN PANTALLA (req 6): "de hace 2s" o
// "sin datos en pantalla aún" cuando ningún ciclo llegó a leer.
func (lv *liveVista) edadDatos(nowMS int64) string {
	if lv.ultimos.IsZero() {
		return "sin datos en pantalla aún"
	}
	return "de " + humanAgo(lv.ultimos.UnixMilli(), nowMS)
}

// escribirDelta emite UNA línea por CAMBIO (req 4): en pipe, la línea humana
// del evento; con --json, un objeto JSON por línea (JSONL compacto).
func (lv *liveVista) escribirDelta(e eventoVivo) {
	if lv.opts.JSON {
		_ = json.NewEncoder(lv.out).Encode(e)
		return
	}
	fmt.Fprintln(lv.out, e.texto(lv.now().UnixMilli()))
}

// renderFrame escribe el frame completo del --live (req 3/5/6 + Encargo 8):
// cabecera con la salud del daemon (TextoCabecera del punto 1), bloque de
// resumen (resumenStatus), tabla con las filas cambiadas resaltadas
// (buildStatusTable), registro de eventos y pie con la edad de los datos.
// En fallo de lectura (view == lv.prev, ultErr vigente) el aviso — con la
// edad — va ENCIMA de la tabla: los datos del último refresco exitoso
// siguen visibles (decisión documentada en DESIGN.md).
//
// Repintado CORRECTO (Encargo 8, req 1 — el residuo que diagnosticó el
// Encargo 7 venía de tres defectos, todos corregidos aquí):
//
//   - cada línea del frame se escribe seguida de \x1b[K (borrar hasta el
//     fin de la línea): una línea nueva más corta que la que ocupaba esa
//     posición NO deja la cola de la anterior;
//   - el frame se presupuesta contra el viewport medido (tamTerminal: se
//     lee en CADA ciclo — el usuario puede redimensionar; sin consola
//     medible, 120×24): JAMÁS excede la altura, así el refresco no hace
//     SCROLL y el cursor-home + clear-below del ciclo siguiente siempre
//     alcanza lo pintado antes. Con más filas de agentes que las que caben,
//     la tabla se corta con un contador honesto ("… +N filas más") — la
//     paginación no existe en un --live sin teclado y el scroll está
//     prohibido por el residuo que produce;
//   - el fin de línea del frame es CRLF explícito (frameNL): un \n suelto
//     no garantiza volver a la columna 0 (xterm/Windows Terminal lo
//     interpretan como LF puro bajo VT) — el frame saldría en diagonal y
//     el pie quedaría pegado a otras líneas.
//
// El refresco es cursor-home + clear-below DENTRO de la pantalla alterna —
// JAMÁS \x1b[2J (limpiar la pantalla entera está prohibido, req 3).
func (lv *liveVista) renderFrame(now time.Time, view *StatusView, cambios []eventoVivo) {
	if lv.screen == nil {
		return
	}
	nowMS := now.UnixMilli()
	sal := lv.ultSal
	sal.NowMS = nowMS
	ancho, alto := lv.tamTerminal()
	usable := alto - 1 // el último \r\n del frame no debe hacer scroll

	// --- líneas fijas: cabecera, aviso (si la lectura falló) y resumen
	var lineas []string
	lineas = append(lineas, línea(fmt.Sprintf(
		"mirlum status --live — cada %s — ventana %s — %s",
		humanDur(lv.interval), humanDur(lv.window), sal.TextoCabecera()), ancho))
	if lv.ultErr != "" {
		// Fallo de lectura en ESTE ciclo: los datos de la tabla son los
		// del ÚLTIMO refresco exitoso (view == lv.prev) — el aviso (con
		// la edad) va ENCIMA de la tabla (req 6: honestidad sobre datos
		// viejos; el doc promete que los últimos datos se mantienen).
		lineas = append(lineas, línea("aviso: "+lv.ultErr, ancho))
	}
	var resumen []string
	if view != nil {
		var rb strings.Builder
		resumenStatus(&rb, view)
		resumen = strings.Split(strings.TrimRight(rb.String(), "\n"), "\n")
	}

	// --- presupuesto (Encargo 8, req 1): el frame JAMÁS excede el viewport.
	// Estructura: cabecera [+ aviso] + resumen + [sep] + tabla(2+filas) +
	// [+ sep + "eventos:" + n] + sep + pie. El pie va SIEMPRE en su propia
	// línea con una en blanco antes (req 3); si no cabe todo, ceden primero
	// los eventos, luego las líneas del resumen (cabecera y pie se quedan).
	//
	// El aviso (lectura fallida) ya está en `lineas` (encima de la tabla) y
	// ENTRA en el presupuesto: sin contarlo el frame desborda `usable` en
	// exactamente 1 línea y la guardia final recorta el PIE — la edad de los
	// datos desaparecía exactamente en el ciclo de fallo (revisión Encargo 8;
	// repro: TestDiagnosticoResiduoAvisoEntraEnPresupuesto).
	avisoN := 0
	if lv.ultErr != "" {
		avisoN = 1
	}
	eventosN := 0
	if len(lv.eventos) > 0 {
		eventosN = len(lv.eventos) + 2 // + sep + "eventos:"
	}
	sep1 := 0
	if view != nil {
		sep1 = 1 // separador en blanco entre el resumen y la tabla
	}
	for eventosN > 0 && 1+avisoN+len(resumen)+sep1+eventosN+2 > usable {
		eventosN = 0 // los eventos ceden ENTEROS antes que la tabla
	}
	for len(resumen) > 0 && 1+avisoN+len(resumen)+sep1+eventosN+2 > usable {
		resumen = resumen[:len(resumen)-1]
	}
	for i, l := range resumen {
		resumen[i] = línea(l, ancho)
	}
	lineas = append(lineas, resumen...)

	// --- tabla con tope de filas
	if view != nil {
		lineas = append(lineas, "")                                              // sep entre resumen y tabla
		filasDisp := usable - (1 + avisoN + len(resumen) + 1 + eventosN + 2) - 2 // -2: cabecera+separador de la tabla
		totalFilas := 0
		for _, a := range view.Agents {
			totalFilas += 1 + len(a.Children)
		}
		cambID := map[string]bool{}
		for _, e := range cambios {
			if e.Tipo == "estado" {
				cambID[e.AgenteID] = true
			}
		}
		switch {
		case filasDisp < 1:
			// Terminal que no da para NI UNA fila de tabla: contador honesto.
			lineas = append(lineas, línea(fmt.Sprintf(
				"(la terminal es de %d filas: %d filas de agentes no caben — agranda la ventana o filtra con --harness/--estado/--agent)", alto, totalFilas), ancho))
		default:
			var tb strings.Builder
			buildStatusTable(view, sal, cambID, ancho).render(&tb)
			tlineas := strings.Split(strings.TrimRight(tb.String(), "\n"), "\n")
			if len(tlineas) > 2+filasDisp {
				// Más filas de agentes que las que caben: primeras N-1 y
				// contador (el --live no desplaza: sin paginación posible
				// y el scroll deja residuo — Encargo 8, req 1).
				nMas := len(tlineas) - 2 - (filasDisp - 1)
				tlineas = append(tlineas[:2+filasDisp-1], línea(fmt.Sprintf(
					"… +%d filas más — agranda la terminal o filtra con --harness/--estado/--agent", nMas), ancho))
			}
			lineas = append(lineas, tlineas...)
		}
	}

	// --- registro de eventos (req 5): más reciente ARRIBA, tope del
	// presupuesto (terminales bajas lo sacrifican antes que la tabla)
	if eventosN > 0 {
		lineas = append(lineas, "")
		lineas = append(lineas, línea("eventos:", ancho))
		for _, e := range lv.eventos[:eventosN-2] {
			lineas = append(lineas, línea("  "+e.texto(nowMS), ancho))
		}
	}

	// --- pie, SIEMPRE en su propia línea (req 3), precedido de una en blanco.
	// El pie pasa por el recorte como TODA línea del frame (req 2): con la
	// tabla llena y un pie más ancho que la terminal el wrap añadía una fila
	// física → \r\n final empuja un SCROLL — residuo fuera del alcance del
	// clear-below (revisión Encargo 8; repro:
	// TestDiagnosticoResiduoPieMasAnchoQueTerminal).
	lineas = append(lineas, "")
	if lv.ultimos.IsZero() {
		lineas = append(lineas, línea("(sin datos aún · Ctrl+C para salir)", ancho))
	} else {
		lineas = append(lineas, línea(fmt.Sprintf("(datos de %s · Ctrl+C para salir)", humanAgo(lv.ultimos.UnixMilli(), nowMS)), ancho))
	}
	// Guardia final (defensiva: el presupuesto ya lo garantiza).
	if len(lineas) > usable {
		lineas = lineas[:usable]
	}

	// --- emisión: \x1b[H + cada línea seguida de \x1b[K + CRLF, y al final
	// \x1b[0J para lo que sobre DEBAJO (req 1; jamás \x1b[2J, req 3).
	var b strings.Builder
	b.WriteString(seqCursorHome)
	for _, l := range lineas {
		b.WriteString(l)
		b.WriteString(seqClearLine)
		b.WriteString(frameNL)
	}
	b.WriteString(seqClearBelow) // SOLO desde el cursor hacia abajo (req 3)
	lv.screen.escribir(b.String())
}

// línea recorta s al ancho de la terminal (Encargo 8, req 2: TODA línea del
// frame cabe — una línea más ancha haría wrap y con él scroll). Los ANSI no
// cuentan al medir (visibleLen).
func línea(s string, ancho int) string {
	if ancho > 0 && visibleLen(s) > ancho {
		return truncarVisible(s, ancho)
	}
	return s
}

// ---------------------------------------------------------------- bucle

// runStatusLive es el punto de entrada del --live: resuelve el modo de
// salida (pantalla alterna vs delta), arma la captura de Ctrl+C/SIGTERM y
// corre el bucle. Devuelve (exit, última vista, error): exit 0 en la salida
// por señal (terminal ya restaurada); error solo en el arranque (sin buffer).
func runStatusLive(ctx context.Context, ps paths.PathSet, cfg config.Config, opts StatusOptions, interval time.Duration, out *os.File, stderr io.Writer) (int, *StatusView, error) {
	if !fileExists(ps.Buffer) {
		return 1, nil, fmt.Errorf("--live es lector puro del buffer y %s no existe: corre `mirlum watch` primero (la vista en vivo no ejecuta el barrido frío del one-shot)", ps.Buffer)
	}
	lv := &liveVista{
		ps:       ps,
		cfg:      cfg,
		opts:     opts,
		window:   ventanaStatus(opts, cfg),
		interval: interval,
		out:      out,
		errw:     stderr,
		now:      opts.now,
		tam:      tamTerminalDe(out), // tamaño medido en CADA ciclo (Encargo 8, req 2)
	}
	// Encargo 6 (req 4/5): la supervisión se sondea UNA vez (la cabecera del
	// frame la reporta en cada ciclo con el dato ya calculado).
	lv.supervision = sondearSupervision()
	// Modo de salida (req 3/4): pantalla alterna SOLO con terminal y sin
	// --json (un JSONL de deltas no tiene sentido en una pantalla que se
	// reescribe); pipe, --json o consola legacy → una línea por cambio.
	if !opts.JSON {
		lv.screen = nuevaLiveScreen(out)
		if lv.screen == nil && isTTY(out) {
			fmt.Fprintln(stderr, "aviso: la consola no soporta secuencias VT (o el color está degradado) — modo delta: una línea por cambio")
		}
	}

	// Ctrl+C / SIGTERM (req 3): la señal termina la ESPERA del bucle y la
	// salida limpia — la restauración de la terminal corre en el defer de
	// correrLive en TODAS las rutas (señal, contexto, error fatal).
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigc)
	wait := func(d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sigc:
			return errInterrumpido
		case <-t.C:
			return nil
		}
	}
	exit, view, err := correrLive(ctx, lv, wait, 0)
	if err != nil {
		return 1, view, err
	}
	return exit, view, nil
}

// correrLive es el bucle del --live (separable para tests: `wait` inyectable
// y tope de ciclos — 0 = hasta señal/contexto, producción). El bucle es
// SECUENCIAL (req de arrastre): un ciclo nuevo NUNCA arranca antes de que el
// anterior termine — si un ciclo dura más que --interval, se ENCADENA (el
// siguiente corre en cuanto termina el anterior) y jamás se acumulan
// lectores en paralelo.
func correrLive(ctx context.Context, lv *liveVista, wait func(time.Duration) error, maxCycles int) (int, *StatusView, error) {
	// Entrada y restauración de la terminal (req 3) aquí, en el bucle: el
	// defer corre en TODAS las salidas — Ctrl+C/SIGTERM, contexto o error —
	// y sobre *liveScreen nil es no-op (modo delta).
	lv.screen.enter()
	defer lv.screen.restore()
	for ciclo := 1; ; ciclo++ {
		if err := lv.ciclo(ctx); err != nil {
			return 1, lv.prev, err
		}
		if maxCycles > 0 && ciclo >= maxCycles {
			return 0, lv.prev, nil
		}
		if err := wait(lv.interval); err != nil {
			// Ctrl+C / SIGTERM / contexto: salida limpia (exit 0).
			return 0, lv.prev, nil
		}
	}
}
