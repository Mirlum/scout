package cli

// liveScreen: la mecánica de refresco del `--live` (v1.6, punto 4, req 3).
//
// ELECCIÓN DOCUMENTADA — pantalla alterna (alternate screen buffer), con
// refresco por ciclo cursor-home + clear-below DENTRO de ella:
//
//   - El contenido del usuario (shell, scrollback del buffer primario) queda
//     intacto durante la sesión y al salir se devuelve TAL CUAL: la
//     restauración (\x1b[?25h + \x1b[?1049l + modo de consola en Windows)
//     corre SIEMPRE, incluida la salida por Ctrl+C/SIGTERM.
//   - Por ciclo NUNCA se limpia la pantalla entera (prohibido): solo
//     \x1b[H (cursor al inicio) +, DESPUÉS de cada línea del frame,
//     \x1b[K (borrar hasta el fin de la línea — Encargo 8, req 1) + al
//     terminar el frame \x1b[0J (borrar DESDE el cursor hacia abajo, los
//     restos del frame anterior). El frame JAMÁS excede la altura de la
//     terminal (renderFrame lo presupuesta contra el viewport medido:
//     un frame más alto haría SCROLL y el residuo saldría del alcance del
//     clear-below — diagnóstico del Encargo 7/8).
//   - En Windows el soporte VT lo activa el MISMO mecanismo del punto 2
//     (enableWindowsVT, color_windows.go — SetConsoleMode/VT sobre stdout);
//     el modo de consola observado al ENTRAR se guarda y se RESTAURA al
//     salir (live_screen_windows.go) — en las 3 plataformas.
//
// Degradación honesta: sin terminal (pipe) o consola legacy de Windows sin
// VT → nuevaLiveScreen devuelve nil y el --live corre en modo delta (una
// línea por cambio, req 4).

import (
	"fmt"
	"io"
	"os"
)

// Secuencias del refresco (el resto de ANSI vive en render.go).
const (
	seqAltEnter   = "\x1b[?1049h" // ENTRAR a la pantalla alterna
	seqAltExit    = "\x1b[?1049l" // volver al buffer primario (restauración)
	seqCursorHide = "\x1b[?25l"   // ocultar cursor (sin parpadeo por refresco)
	seqCursorShow = "\x1b[?25h"   // cursor visible de nuevo (restauración)
	seqCursorHome = "\x1b[H"      // cursor al inicio (refresco por ciclo)
	seqClearBelow = "\x1b[0J"     // borrar DESDE el cursor (jamás \x1b[2J)
	// seqClearLine (Encargo 8, req 1): \x1b[K — borrar HASTA EL FIN DE LA
	// LÍNEA tras escribir cada línea del frame. Sin ella, una línea nueva
	// más corta que la que tenía esa posición en el frame anterior deja la
	// cola de la vieja en pantalla (los "restos de texto entre frames" que
	// diagnosticó el Encargo 7 — p. ej. 'hace 19.8h· Ctrl+C para salir)').
	seqClearLine = "\x1b[K"
)

// frameNL es el fin de línea del frame (Encargo 8, req 1): CRLF EXPLÍCITO.
// Un \n suelto NO garantiza volver a la columna 0 — xterm/Windows Terminal/
// iTerm2 lo interpretan como LF puro (columna preservada) cuando la app
// pinta con secuencias VT, y el frame saldría en diagonal (el "pie pegado a
// otras líneas"). El CRLF explícito es correcto en AMBAS familias de
// terminal; con la disciplina ONLCR de conhost/termios el \n extra es no-op.
const frameNL = "\r\n"

// liveScreen es el estado de la terminal durante el --live.
type liveScreen struct {
	out       io.Writer // destino del frame (stdout en producción)
	file      *os.File  // handle para el modo de consola de Windows
	tty       bool      // terminal con soporte VT (pipe/legacy → nil screen)
	modo      uint32    // modo de consola guardado al entrar (Windows)
	tieneModo bool      // false = nada que restaurar por API (POSIX/pipe)
}

// nuevaLiveScreen decide el modo de salida. Devuelve nil cuando NO hay
// pantalla alterna posible: stdout no es terminal (pipe) o —en Windows— la
// consola no acepta VT (legacy); el caller cae al modo delta con aviso.
func nuevaLiveScreen(out *os.File) *liveScreen {
	if !isTTY(out) || !enableWindowsVT(out) {
		return nil
	}
	s := &liveScreen{out: out, file: out, tty: true}
	s.modo, s.tieneModo = saveConsoleMode(out)
	return s
}

// enter entra a la pantalla alterna y oculta el cursor.
func (s *liveScreen) enter() {
	if s == nil || !s.tty {
		return
	}
	fmt.Fprint(s.out, seqAltEnter+seqCursorHide)
}

// home posiciona el cursor al inicio para el refresco del ciclo (el frame
// añade \x1b[0J al final: borrar solo desde el cursor — JAMÁS \x1b[2J).
func (s *liveScreen) home() {
	if s == nil || !s.tty {
		return
	}
	fmt.Fprint(s.out, seqCursorHome)
}

// escribir vuelca UN frame completo (un solo Write, sin parpadeos).
func (s *liveScreen) escribir(frame string) {
	if s == nil || !s.tty {
		return
	}
	fmt.Fprint(s.out, frame)
}

// restore devuelve la terminal EXACTAMENTE como estaba (req 3): cursor
// visible, buffer primario y —en Windows— el modo de consola guardado en
// enter(). Idempotente y segura sobre *liveScreen nil (modo delta).
func (s *liveScreen) restore() {
	if s == nil || !s.tty {
		return
	}
	// Primero las secuencias (salir de la alterna exige VT aún activo en
	// Windows), luego el modo de consola como estaba.
	fmt.Fprint(s.out, seqCursorShow+seqAltExit)
	if s.tieneModo {
		restoreConsoleMode(s.file, s.modo)
	}
}
