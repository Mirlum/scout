package cli

// DIAGNÓSTICO del Encargo 8 (búfer de pantalla virtual): reproducir ANTES del
// fix el residuo que reportó el propietario (07-12): restos de texto entre
// frames del --live, el pie pegado a otras líneas, filas del frame anterior
// visibles ("hace 3m" entre restos, "Terapp 15gxl" ×2).
//
// La mecánica pre-fix: renderFrame escribe el frame completo tras \x1b[H con
// SOLO cursor-home + clear-below al final — SIN \x1b[K por línea y SIN tope
// de altura. La pantalla virtual de este archivo emula el comportamiento de
// una terminal REAL (las dos familias que existen):
//
//   - strictLF (xterm/Windows Terminal/iTerm2): un \n suelto BAJA sin volver
//     a la columna 0 — con secuencias VT la terminal no traduce el stream.
//   - onlcr (conhost legacy / termios OPOST|ONLCR): \n equivale a CRLF.
//
// Con la mecánica pre-fix queda residuo en AMBAS familias: colas del frame
// anterior que el frame nuevo (más corto en algún punto) no cubre — sin
// \x1b[K por línea nadie borra hasta el fin de la línea — y, cuando el frame
// excede el viewport (12 raíces × hijas anidadas), scroll + residuo del
// frame anterior tras el \x1b[H del ciclo siguiente.
//
// El ORÁCULO de "no hay residuo": pintar frame(previo) y luego frame(nuevo)
// en la MISMA pantalla debe dejar EXACTAMENTE lo que deja pintar
// frame(nuevo) solo. Cualquier byte del frame previo que sobreviva (cola de
// una línea más larga, fila desplazada por scroll) hace que la pantalla
// difiera — y ese diff es el residuo que ve el propietario.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/agentloc"
	"github.com/duvango/mirlum/internal/daemon"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
)

// screenBuf es el búfer de pantalla virtual (solo tests): una rejilla w×h de
// runas con cursor y scroll, que procesa el stream que escribe el --live.
type screenBuf struct {
	w, h    int
	grid    []rune // w*h, fila por fila
	cx, cy  int
	scrolls int  // filas de scroll acumuladas (un frame correcto: 0)
	onlcr   bool // false = LF estricto (columna preservada)
	inEsc   bool // dentro de una secuencia ANSI (ocupa 0 columnas)
	pend    bool // wrap diferido: se escribió la última columna (xterm/conhost)
}

func newScreenBuf(w, h int, onlcr bool) *screenBuf {
	s := &screenBuf{w: w, h: h, onlcr: onlcr}
	s.grid = make([]rune, w*h)
	for i := range s.grid {
		s.grid[i] = ' '
	}
	return s
}

func (s *screenBuf) set(x, y int, c rune) { s.grid[y*s.w+x] = c }

func (s *screenBuf) feed(str string) {
	rs := []rune(str)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\x1b':
			// secuencia de escape: \x1b [ params final  (CSI) o \x1b<x>
			if i+1 >= len(rs) {
				return
			}
			if rs[i+1] != '[' {
				if rs[i+1] == ']' {
					// OSC: hasta BEL o ST — no ocurre en nuestros frames
					for j := i + 2; j < len(rs); j++ {
						if rs[j] == '\a' || rs[j] == '\x1b' {
							i = j
							break
						}
					}
					continue
				}
				i++ // \x1b<x> (p. ej. \x1bM): sin efecto en la rejilla
				continue
			}
			j := i + 2
			for j < len(rs) && (rs[j] < '@' || rs[j] > '~') {
				j++ // parámetros/intermedios
			}
			if j >= len(rs) {
				return
			}
			s.csi(rs[j], string(rs[i+2:j]))
			i = j
		case c == '\n':
			if s.onlcr {
				s.cx = 0
			}
			s.pend = false
			s.cy++
			for s.cy >= s.h {
				s.scroll()
			}
		case c == '\r':
			s.cx = 0
			s.pend = false
		default:
			s.put(c)
		}
	}
}

// csi aplica la secuencia CSI que el --live usa (y SOLO esas: el frame jamás
// emite otras — cualquier otra se ignora como haría una terminal que no la
// implementara, sin corromper el test).
func (s *screenBuf) csi(final rune, params string) {
	switch final {
	case 'H': // cursor home (el refresco del --live)
		s.cx, s.cy, s.pend = 0, 0, false
	case 'J': // 0J / J: borrar desde el cursor hasta el fin de pantalla
		if params == "" || params == "0" {
			for x := s.cx; x < s.w; x++ {
				s.set(x, s.cy, ' ')
			}
			for y := s.cy + 1; y < s.h; y++ {
				for x := 0; x < s.w; x++ {
					s.set(x, y, ' ')
				}
			}
		}
	case 'K': // 0K / K: borrar desde el cursor hasta el fin de la línea
		if params == "" || params == "0" {
			for x := s.cx; x < s.w; x++ {
				s.set(x, s.cy, ' ')
			}
		}
	case 'h', 'l': // ?1049 (pantalla alterna) / ?25 (cursor): sin efecto en la rejilla
	}
}

func (s *screenBuf) put(c rune) {
	// Wrap DIFERIDO (como xterm/conhost/Windows Terminal): escribir en la
	// última columna deja el cursor EN ella; el carácter siguiente (o el
	// avance implícito) es lo que baja de fila — así una línea de exactamente
	// el ancho de la terminal no crea una fila fantasma.
	if s.pend {
		s.cx = 0
		s.cy++
		for s.cy >= s.h {
			s.scroll()
		}
		s.pend = false
	}
	s.set(s.cx, s.cy, c)
	if s.cx >= s.w-1 {
		s.pend = true
	} else {
		s.cx++
	}
}

// scroll desplaza la rejilla una fila hacia arriba (la fila 0 se pierde): el
// contenido que sale del viewport ya no lo alcanza el siguiente
// cursor-home + clear-below.
func (s *screenBuf) scroll() {
	copy(s.grid, s.grid[s.w:])
	for i := len(s.grid) - s.w; i < len(s.grid); i++ {
		s.grid[i] = ' '
	}
	s.cy = s.h - 1
	s.pend = false
	s.scrolls++
}

func (s *screenBuf) text() string {
	rows := make([]string, s.h)
	for y := 0; y < s.h; y++ {
		rows[y] = strings.TrimRight(string(s.grid[y*s.w:(y+1)*s.w]), " ")
	}
	return strings.Join(rows, "\n")
}

// modosDeTerminal: las dos familias de comportamiento de \n que existen.
func modosDeTerminal() []struct {
	nombre string
	onlcr  bool
} {
	return []struct {
		nombre string
		onlcr  bool
	}{
		{"terminal estricta (LF conserva columna)", false},
		{"terminal con ONLCR (\\n=CRLF)", true},
	}
}

// repintado es el oráculo: pinta los frames EN ORDEN en la misma pantalla y
// devuelve lo que quedó (con la geometría dada).
func repintado(w, h int, onlcr bool, frames ...string) (texto string, scrolls int) {
	s := newScreenBuf(w, h, onlcr)
	for _, f := range frames {
		s.feed(f)
	}
	return s.text(), s.scrolls
}

// pantallaDe pinta UN frame solo (lo que la terminal mostraría sin previo).
func pantallaDe(w, h int, onlcr bool, solo string) string {
	s := newScreenBuf(w, h, onlcr)
	s.feed(solo)
	return s.text()
}

// lvEnPantalla arma una liveVista con pantalla alterna sobre buf, reloj
// fijo y tamaño de terminal INYECTADO (los ciclos del test clonan y cambian
// el buffer de salida).
func lvEnPantalla(ps paths.PathSet, buf *bytes.Buffer, ck *relojFalso) *liveVista {
	return lvTam(ps, buf, ck, 120, 30)
}

func lvTam(ps paths.PathSet, buf *bytes.Buffer, ck *relojFalso, ancho, alto int) *liveVista {
	return &liveVista{
		ps: ps, cfg: defaultCfg(), opts: StatusOptions{Clock: ck},
		window: 24 * time.Hour, interval: 2 * time.Second,
		out: io.Discard, errw: io.Discard, now: ck.Now,
		screen: &liveScreen{out: buf, tty: true},
		tam:    func() (int, int) { return ancho, alto },
	}
}

// ---------------------------------------------------------------- caso 1
// Filas MÁS CORTAS que las del frame anterior (colas horizontales). Dos
// encogimientos reales: (a) el display_name de la sesión se acorta
// (agent_locations actualizado); (b) un ciclo con aviso largo de lectura
// fallida ENCIMA de la tabla seguido de un ciclo limpio. Sin \x1b[K por
// línea, la cola del frame anterior queda en pantalla — el "resto de texto
// entre frames" y el "pie pegado a otras líneas" del propietario (p. ej.
// 'hace 19.8h· Ctrl+C para salir)').
func TestDiagnosticoResiduoFilasMasCortas(t *testing.T) {
	for _, modo := range modosDeTerminal() {
		t.Run(modo.nombre, func(t *testing.T) {
			ctx := context.Background()
			ps := tmpPathSet(t)
			release := holdLockFile(t, ps.DaemonLock)
			defer release()
			base := time.Now().Add(-time.Hour).Truncate(time.Second)
			ck := &relojFalso{t: base}
			agentID := "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5F"
			ahora := base.UnixMilli()
			wr := writeBuffer(t, ps, []store.AgentRow{agentRow(agentID, "opencode", "", ahora)},
				[]model.Sample{sampleOf(agentID, base.Add(-40*time.Second).UnixMilli(), model.EstadoOK, "actividad_reciente", 100, nil)})
			dirLargo := "C:/Users/Casa/proyectos/proyecto-con-nombre-muy-largo-de-mas"
			if err := wr.PersistCycle(ctx, nil, nil, nil, nil, nil, nil, store.AgentLocationRow{
				AgentID: agentID, WorkingDirectory: dirLargo, Host: "h",
				DisplayName: "proyecto-con-nombre-muy-largo " + agentloc.ShortSessionID(agentID), UpdatedAt: ahora,
			}); err != nil {
				t.Fatal(err)
			}

			var frame1, frame2, frameAviso, frame4 bytes.Buffer
			if err := lvEnPantalla(ps, &frame1, ck).ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(frame1.String(), "proyecto-con-nombre-muy") {
				t.Fatalf("frame 1 sin el nombre largo (marcado antes del recorte):\n%s", frame1.String())
			}
			if strings.Contains(frame2.String(), "proyecto-con-nombre-muy") {
				t.Fatalf("frame 2 aún con el nombre largo:\n%s", frame2.String())
			}

			// El propietario renombra el proyecto: la fila del frame 2 es
			// MÁS CORTA (misma posición, menos caracteres).
			if err := wr.PersistCycle(ctx, nil, nil, nil, nil, nil, nil, store.AgentLocationRow{
				AgentID: agentID, WorkingDirectory: "C:/Users/Casa/proyectos/corto", Host: "h",
				DisplayName: "corto " + agentloc.ShortSessionID(agentID), UpdatedAt: ahora,
			}); err != nil {
				t.Fatal(err)
			}
			ck.t = ck.t.Add(2 * time.Second)
			if err := lvEnPantalla(ps, &frame2, ck).ciclo(ctx); err != nil {
				t.Fatal(err)
			}

			// Ciclo con aviso LARGO (lectura fallida) y ciclo limpio: la
			// fila del aviso se retira y lo que queda debajo sube.
			_ = wr.Close() // la limpieza de writeBuffer cierra de nuevo (idempotente)
			if err := os.Remove(ps.Buffer); err != nil {
				t.Fatal(err)
			}
			ck.t = ck.t.Add(2 * time.Second)
			if err := lvEnPantalla(ps, &frameAviso, ck).ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(frameAviso.String(), "aviso: lectura del buffer falló") {
				t.Fatalf("el ciclo fallido no mostró el aviso:\n%s", frameAviso.String())
			}
			writeBuffer(t, ps, []store.AgentRow{agentRow(agentID, "opencode", "", ahora)},
				[]model.Sample{sampleOf(agentID, base.Add(-40*time.Second).UnixMilli(), model.EstadoOK, "actividad_reciente", 100, nil)})
			ck.t = ck.t.Add(2 * time.Second)
			if err := lvEnPantalla(ps, &frame4, ck).ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(frame4.String(), "aviso:") {
				t.Fatalf("el ciclo limpio arrastró el aviso:\n%s", frame4.String())
			}

			// ORÁCULO sobre los dos encogimientos: repintar sobre el frame
			// previo deja EXACTAMENTE lo que deja el frame nuevo solo.
			for _, c := range []struct {
				nombre      string
				prev, nuevo string
			}{
				{"fila más corta (nombre acortado)", frame1.String(), frame2.String()},
				{"aviso retirado (frame se acorta)", frameAviso.String(), frame4.String()},
			} {
				got, _ := repintado(120, 30, modo.onlcr, c.prev, c.nuevo)
				esperado := pantallaDe(120, 30, modo.onlcr, c.nuevo)
				if got != esperado {
					t.Errorf("RESIDUO CONFIRMADO (%s / %s): la pantalla tras repintar difiere del frame nuevo solo:\n--- EN PANTALLA ---\n%s\n--- ESPERADO (frame nuevo solo) ---\n%s", modo.nombre, c.nombre, got, esperado)
				}
			}
		})
	}
}

// ---------------------------------------------------------------- caso 2
// Frame más ALTO que el viewport (12 raíces + hijas anidadas): hace SCROLL —
// y el ciclo siguiente (cursor-home + clear-below) pinta sobre el frame
// desplazado dejando residuo del anterior. Es el caso real del host ("12
// raíces en cabecera vs 13 en tabla", "Terapp 15gxl ×2", filas "hace 3m"
// entre restos): las filas del frame 1 llevaban la MISMA sesión con edad más
// vieja ("hace 40s") que el frame 2 ("hace 42s") — no son otra fuente de
// datos: son residuo del frame anterior, tal como desmiente comparar contra
// UNA ejecución de `status --json` (edades frescas, una fila por sesión).
func TestDiagnosticoResiduoFrameExcedeViewport(t *testing.T) {
	for _, modo := range modosDeTerminal() {
		t.Run(modo.nombre, func(t *testing.T) {
			ctx := context.Background()
			ps := tmpPathSet(t)
			release := holdLockFile(t, ps.DaemonLock)
			defer release()
			base := time.Now().Add(-time.Hour).Truncate(time.Second)
			ck := &relojFalso{t: base}

			// 12 raíces × 3 hijas = 48 filas de tabla: con cabecera, resumen
			// y pie el frame ronda las 56 líneas — más alto que CUALQUIER
			// viewport de 30 filas (caso real del host: 12 raíces, 82 hijas
			// → ~100 líneas).
			var agents []store.AgentRow
			var samples []model.Sample
			for i := 0; i < 12; i++ {
				rid := fmt.Sprintf("opencode:opencode.db:ses_raiz%02d0000zzzzz", i)
				agents = append(agents, agentRow(rid, "opencode", "", base.UnixMilli()))
				samples = append(samples, sampleOf(rid, base.Add(-40*time.Second).UnixMilli(), model.EstadoOK, "actividad_reciente", 100, nil))
				for j := 0; j < 3; j++ {
					cid := fmt.Sprintf("opencode:opencode.db:ses_hija%02d%02d00zzzzz", i, j)
					agents = append(agents, agentRow(cid, "opencode", rid, base.UnixMilli()))
					samples = append(samples, sampleOf(cid, base.Add(-40*time.Second).UnixMilli(), model.EstadoOK, "actividad_reciente", 10, nil))
				}
			}
			writeBuffer(t, ps, agents, samples)

			var frame1, frame2 bytes.Buffer
			if err := lvTam(ps, &frame1, ck, 120, 30).ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(frame1.String(), "hace 40s") {
				t.Fatalf("frame 1 sin el marcador 'hace 40s' (cabecera y filas):\n%s", frame1.String())
			}
			ck.t = ck.t.Add(2 * time.Second)
			// Frame 2: la MISMA sesión con edad fresca "hace 42s".
			if err := lvTam(ps, &frame2, ck, 120, 30).ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(frame2.String(), "hace 42s") {
				t.Fatalf("frame 2 sin el marcador 'hace 42s':\n%s", frame2.String())
			}

			txt, scrolls := repintado(120, 30, modo.onlcr, frame1.String(), frame2.String())
			if scrolls > 0 {
				t.Errorf("el frame hizo scroll %d fila(s) — un frame NUNCA debe exceder la altura de la terminal", scrolls)
			}
			// El marcador de cada frame sobrevive íntegro en la CABECERA (no
			// en las celdas, que el recorte por ancho acorta — req 2): la
			// edad del frame 1 ("hace 40s") NO puede quedar en pantalla tras
			// repintar el frame 2 ("hace 42s").
			if strings.Contains(txt, "hace 40s") {
				t.Errorf("RESIDUO CONFIRMADO (%s): la pantalla conserva la cabecera del FRAME ANTERIOR ('hace 40s') junto a la fresca:\n%s", modo.nombre, txt)
			}
			if !strings.Contains(txt, "hace 42s") {
				t.Errorf("el frame 2 no se pintó completo:\n%s", txt)
			}
			if n := strings.Count(txt, "raiz00"); n > 1 {
				t.Errorf("RESIDUO CONFIRMADO (%s): la misma fila aparece %d veces (caso 'Terapp 15gxl' ×2):\n%s", modo.nombre, n, txt)
			}
			// ORÁCULO: repintar sobre el frame anterior debe dejar EXACTAMENTE
			// lo que deja el frame nuevo solo.
			esperado := pantallaDe(120, 30, modo.onlcr, frame2.String())
			if txt != esperado {
				t.Errorf("RESIDUO CONFIRMADO (%s): la pantalla tras repintar difiere del frame nuevo solo:\n--- EN PANTALLA ---\n%s\n--- ESPERADO ---\n%s", modo.nombre, txt, esperado)
			}
		})
	}
}

// ---------------------------------------------------------------- caso 3
// REVISIÓN del Encargo 8, fix 1 — el aviso ENTRA en el presupuesto: la línea
// de aviso (lectura fallida) ya estaba en `lineas`, pero los dos bucles de
// cesión (eventos, resumen) y `filasDisp` no la contaban → el frame
// desbordaba `usable` en EXACTAMENTE 1 línea y la guardia final
// (`lineas[:usable]`) recortaba el PIE — la edad de los datos
// ("datos de hace 2s · Ctrl+C para salir") desaparecía justo en el ciclo de
// fallo, cuando más importa. Con la tabla LLENA (el contador "… +N filas
// más" en pantalla) el desborde ocurre siempre.
func TestDiagnosticoResiduoAvisoEntraEnPresupuesto(t *testing.T) {
	for _, modo := range modosDeTerminal() {
		t.Run(modo.nombre, func(t *testing.T) {
			ctx := context.Background()
			ps := tmpPathSet(t)
			release := holdLockFile(t, ps.DaemonLock)
			defer release()
			base := time.Now().Add(-time.Hour).Truncate(time.Second)
			ck := &relojFalso{t: base}

			// 24 raíces: la tabla llena el presupuesto a 120×30 (contador
			// en pantalla) — la condición bajo la cual el aviso no contado
			// desborda `usable` en 1 y el pie cae por la guardia.
			var agents []store.AgentRow
			var samples []model.Sample
			for i := 0; i < 24; i++ {
				id := fmt.Sprintf("opencode:opencode.db:ses_avis%02d0000zzzzz", i)
				agents = append(agents, agentRow(id, "opencode", "", base.UnixMilli()))
				samples = append(samples, sampleOf(id, base.Add(-40*time.Second).UnixMilli(), model.EstadoOK, "actividad_reciente", 100, nil))
			}
			wr := writeBuffer(t, ps, agents, samples)

			// UNA liveVista viva a través de los ciclos (el redibujo con
			// aviso necesita lv.prev poblado: los datos del ciclo 1).
			var frame1, frameAviso, frame3 bytes.Buffer
			lv := lvEnPantalla(ps, &frame1, ck)
			if err := lv.ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(frame1.String(), "… +") {
				t.Fatalf("precondición: la tabla a 120×30 con 24 raíces no llena el presupuesto (sin contador):\n%s", frame1.String())
			}

			// Fallo de lectura: el aviso entra ENCIMA de la tabla y el
			// frame redibuja lv.prev — el pie debe SEGUIR en pantalla.
			_ = wr.Close() // la limpieza de writeBuffer cierra de nuevo (idempotente)
			if err := os.Remove(ps.Buffer); err != nil {
				t.Fatal(err)
			}
			lv.screen.out = &frameAviso
			ck.t = ck.t.Add(2 * time.Second)
			if err := lv.ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			avisoFrame := frameAviso.String()
			if !strings.Contains(avisoFrame, "aviso: lectura del buffer falló") {
				t.Fatalf("el ciclo fallido no mostró el aviso:\n%s", avisoFrame)
			}
			if !strings.Contains(avisoFrame, "… +") {
				t.Fatalf("precondición: el frame con aviso no lleva la tabla llena:\n%s", avisoFrame)
			}
			// EL REPRO: sin el fix, el aviso no contado desborda `usable`
			// en 1 y la guardia recorta el pie (la edad de los datos).
			if !strings.Contains(avisoFrame, "Ctrl+C para salir") {
				t.Fatalf("el pie fue recortado por la guardia en el ciclo de fallo — la edad de los datos desapareció (aviso fuera del presupuesto):\n%s", avisoFrame)
			}
			// Contador honesto a 120 columnas SIN palabra cortada (revisión:
			// el texto acortado cabe completo — el golden de 120 no muestra
			// el contador porque su tabla no llena el presupuesto).
			if !strings.Contains(avisoFrame, "— agranda la terminal o filtra con --harness/--estado/--agent") {
				t.Fatalf("el contador a 120 columnas quedó cortado a mitad de palabra:\n%s", avisoFrame)
			}

			// Lectura restablecida: ciclo limpio y oráculo de no-residuo
			// (el fix NO introduce residuo al repintar sobre el aviso).
			writeBuffer(t, ps, agents, samples)
			lv.screen.out = &frame3
			ck.t = ck.t.Add(2 * time.Second)
			if err := lv.ciclo(ctx); err != nil {
				t.Fatal(err)
			}
			got, _ := repintado(120, 30, modo.onlcr, avisoFrame, frame3.String())
			esperado := pantallaDe(120, 30, modo.onlcr, frame3.String())
			if got != esperado {
				t.Errorf("RESIDUO CONFIRMADO (%s): la pantalla tras repintar difiere del frame nuevo solo:\n--- EN PANTALLA ---\n%s\n--- ESPERADO (frame nuevo solo) ---\n%s", modo.nombre, got, esperado)
			}
		})
	}
}

// ---------------------------------------------------------------- caso 4
// REVISIÓN del Encargo 8, fix 2 — el pie pasa por el recorte: era la única
// línea del frame sin `línea(s, ancho)`. Con la tabla llena y un pie más
// ancho que la terminal (a 36 columnas, "(datos de hace 20.0h · Ctrl+C para
// salir)" mide 41) el wrap añadía una fila física y el \r\n final empujaba
// un SCROLL — residuo fuera del alcance del clear-below del ciclo
// siguiente (el defecto que la mecánica del Encargo 8 elimina, persistente
// por esta vía).
func TestDiagnosticoResiduoPieMasAnchoQueTerminal(t *testing.T) {
	for _, modo := range modosDeTerminal() {
		t.Run(modo.nombre, func(t *testing.T) {
			base := time.Unix(1_765_000_000, 0).UTC()
			// 26 raíces: la tabla llena el presupuesto a 36×24 (filasDisp
			// 15 → el contador entra y el frame ocupa las 23 filas útiles).
			view := &StatusView{
				GeneratedAtMS:   base.UnixMilli(),
				WindowMS:        (24 * time.Hour).Milliseconds(),
				LastSampleMS:    base.UnixMilli() - 40_000,
				ContractVersion: ContractVersion,
			}
			view.Summary.ByEstado = map[string]int{"OK": 26}
			view.Summary.Agents = 26
			view.Summary.Tokens = 2_600
			for i := 0; i < 26; i++ {
				view.Agents = append(view.Agents, &AgentStatus{
					AgentID:      fmt.Sprintf("opencode:opencode.db:ses_pie%02d0000zzzzz", i),
					Harness:      "opencode",
					Estado:       "OK",
					Reason:       "actividad_reciente",
					Confidence:   "measured",
					DisplayName:  fmt.Sprintf("sesion-pie-%02d zzzzz", i),
					LastSampleMS: base.UnixMilli() - 40_000,
					LastSeenMS:   base.UnixMilli() - 40_000,
				})
			}
			sal := SaludDaemon{
				Probe:        daemon.LockProbe{Exists: true, HolderPID: 999999, PIDAlive: true},
				Running:      true,
				LastSampleMS: view.LastSampleMS,
				StaleAfter:   15 * time.Minute,
			}

			// Precondición del repro: pie LARGO (edad de 20 h) más ancho
			// que la terminal de 36 columnas.
			pie := "(datos de " + humanAgo(base.Add(-20*time.Hour).UnixMilli(), base.UnixMilli()) + " · Ctrl+C para salir)"
			if n := visibleLen(pie); n <= 36 {
				t.Fatalf("precondición: el pie mide %d columnas, no supera las 36 de la terminal: %q", n, pie)
			}

			lv := &liveVista{
				opts:     StatusOptions{Clock: relojDe(base)},
				window:   24 * time.Hour,
				interval: 2 * time.Second,
				out:      io.Discard,
				errw:     io.Discard,
				screen:   &liveScreen{out: &bytes.Buffer{}, tty: true},
				tam:      func() (int, int) { return 36, 24 },
				prev:     view,
				ultSal:   sal,
				ultimos:  base.Add(-20 * time.Hour), // pie largo: "datos de hace 20.0h"
			}
			var frame1, frame2 bytes.Buffer
			lv.screen.out = &frame1
			lv.renderFrame(base, view, nil)
			lv.screen.out = &frame2
			lv.renderFrame(base.Add(2*time.Hour), view, nil) // el pie cambia: "hace 22.0h"

			txt, scrolls := repintado(36, 24, modo.onlcr, frame1.String(), frame2.String())
			if scrolls > 0 {
				t.Errorf("el frame hizo scroll %d fila(s) — el pie sin recortar hizo wrap y el \\r\\n final empujó la pantalla", scrolls)
			}
			// El pie del frame nuevo llegó a pantalla (a 36 columnas la
			// cola se recorta: lo esencial — la edad — queda) y NO queda el
			// del anterior (marcador de residuo).
			if !strings.Contains(txt, "hace 22.0h") || !strings.Contains(txt, "Ctrl+C") {
				t.Errorf("el pie del frame nuevo no quedó en pantalla:\n%s", txt)
			}
			if strings.Contains(txt, "hace 20.0h") {
				t.Errorf("RESIDUO CONFIRMADO (%s): la pantalla conserva la edad del FRAME ANTERIOR ('hace 20.0h'):\n%s", modo.nombre, txt)
			}
			// ORÁCULO: repintar sobre el frame anterior debe dejar
			// EXACTAMENTE lo que deja el frame nuevo solo.
			esperado := pantallaDe(36, 24, modo.onlcr, frame2.String())
			if txt != esperado {
				t.Errorf("RESIDUO CONFIRMADO (%s): la pantalla tras repintar difiere del frame nuevo solo:\n--- EN PANTALLA ---\n%s\n--- ESPERADO ---\n%s", modo.nombre, txt, esperado)
			}
		})
	}
}
