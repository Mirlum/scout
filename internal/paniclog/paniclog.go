// Package paniclog implementa la política de logging del pánico no
// recuperado (§6.2, Encargo 6 req 3 + revisión): mensaje + stack REDUCIDO y
// redactado, stderr + log del sink (mejor esfuerzo), exit 70 (BSD sysexits
// EX_SOFTWARE). Paquete PROPIO (bajo internal) para que lo consuman DOS
// caminos sin ciclo de import (internal/cli importa internal/daemon):
//
//   - main: el recover de main (ReportPanic de internal/cli delega aquí).
//   - daemon: el recover de SUS goroutines de larga vida (consumeEvents,
//     tickers) — un pánico en un goroutine NO invoca los deferred de main,
//     así que ese camino necesita el mismo reporte.
//
// POLÍTICA de logging del pánico (§6.2, elegida y documentada):
//
//   - Se registra el MENSAJE del pánico + el stack de debug.Stack() REDUCIDO:
//     solo las primeras StackFrames tramas, cada una reducida a
//     'paquete.función' + '\tfile:line'. Los VALORES de argumentos del stack
//     se descartan (el runtime los imprime como direcciones/hex: pueden
//     referenciar contenido en memoria). TANTO el mensaje como el stack pasan
//     por el redactado: home → '~' y PatternRedact (claves API, Bearer,
//     emails, rutas con usuario doméstico) — un panic value arbitrario puede
//     llevar rutas o credenciales (revisión del Encargo 6: antes solo el
//     stack iba redactado y el mensaje salía en claro).
//   - JAMÁS contenido de transcript: el stack de Go no lleva contenido de
//     mensajes, y el redactado descarta argumentos y rutas de usuario; el
//     canario de privacidad (§9.2) barre este mismo archivo y seguiría
//     atrapando cualquier contenido que se colara.
//   - El log al sink es MEJOR ESFUERZO: si el datadir no se puede resolver
//     (raro) el pánico queda en stderr igualmente — nunca silencio total.
package paniclog

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/duvango/mirlum/internal/logging"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/redact"
)

// ExitCode es el exit code de un pánico no recuperado (BSD sysexits
// EX_SOFTWARE: error interno del software). No colisiona con 0/1/2/3 (§7).
const ExitCode = 70

// StackFrames: tramas del stack que se conservan (el resto se recorta: lo
// que interesa diagnosticar es la trama del pánico, no toda la pila).
const StackFrames = 12

// Report escribe el pánico a stderr y al log del sink del datadir (mejor
// esfuerzo) y DEVUELVE el exit code (ExitCode). NO llama os.Exit por sí
// misma — documentado: ReportPanic devuelve el código y es el CALLER quien
// termina el proceso con os.Exit (main.go dentro de su recover; el wrapper
// de los goroutines del daemon igual). stack es debug.Stack() del recover.
func Report(rec any, stack []byte) int {
	msg := Message(fmt.Sprintf("%v", rec))
	stk := Stack(stack)
	Write(os.Stderr, msg, stk)
	if ps, err := paths.Default(); err == nil {
		if sink, lerr := logging.Open(filepath.Join(ps.Datadir, "mirlum.log"),
			logging.Options{Stderr: false, Level: "error"}); lerr == nil {
			sink.Logger().Error("panic: pánico no recuperado — el daemon murió de forma abrupta (Encargo 6: no en silencio)",
				"panic", msg, "stack", stk, "pid", os.Getpid())
			sink.Close()
		}
	}
	return ExitCode
}

// Write escribe la línea del pánico ("panic: <msg>\n<stack>") en w — el
// formato que Go imprime para un pánico no recuperado (stderr-only, exit 2:
// el formato NO cambia, cambia el destino y el exit code).
func Write(w io.Writer, msg, stack string) {
	fmt.Fprintf(w, "panic: %s\n%s\n", msg, stack)
}

// Message reduce el MENSAJE del pánico a la política §6.2: home → ~ y
// PatternRedact (revisión del Encargo 6: los errores de parser ya salen
// redactados, pero un panic value arbitrario con rutas o credenciales iba
// en claro al log — ahora mismo tratamiento que el stack).
func Message(msg string) string {
	return redact.PatternRedact(redactHome(msg))
}

// redactHome sustituye el home del usuario por '~' (las rutas de máquina no
// viajan al log más allá del datadir propio).
func redactHome(s string) string {
	if home, _ := os.UserHomeDir(); home != "" {
		s = strings.ReplaceAll(s, home, "~")
	}
	return s
}

// Stack reduce el stack de Go a la política §6.2 (ver arriba): tramas
// 'paquete.función' + file:line, sin valores de argumentos, home → ~.
func Stack(stack []byte) string {
	var out []string
	frames := 0
	recortado := false // la elipsis del tope sale UNA sola vez (revisión Encargo 6)
	for _, raw := range strings.Split(string(stack), "\n") {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		switch {
		case strings.HasPrefix(t, "goroutine "):
			out = append(out, redactHome(t))
		case strings.HasPrefix(line, "\t"):
			// Línea de archivo de la trama actual: "file:line +0x…" →
			// conservamos file:line (la dirección hex no aporta diagnóstico).
			if i := strings.Index(t, " +0x"); i >= 0 {
				t = t[:i]
			}
			out = append(out, "\t"+redactHome(t))
		default:
			// Trama nueva "paquete.func(args)" → se descartan los argumentos
			// (valores del runtime: jamás contenido, §6.2).
			if frames >= StackFrames {
				if !recortado {
					out = append(out, "\t…")
					recortado = true
				}
				break
			}
			frames++
			if i := strings.Index(t, "("); i >= 0 {
				t = t[:i] + "(...)"
			}
			out = append(out, redactHome(t))
		}
	}
	return strings.Join(out, "\n")
}
