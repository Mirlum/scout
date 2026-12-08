// ReportPanic (Encargo 6, req 3): recover de main — el daemon no muere en
// silencio. Un pánico no recuperado se escribe AL LOG del sink
// (<datadir>/agentwatch.log) y a stderr, y el proceso termina con exit 70
// (BSD sysexits EX_SOFTWARE), distinto de los exit codes semánticos 0/1/2/3
// del §7.
//
// POLÍTICA de logging del pánico (§6.2, elegida y documentada):
//
//   - Se registra el MENSAJE del pánico + el stack de debug.Stack() REDUCIDO:
//     solo las primeras panicStackFrames tramas, cada una reducida a
//     'paquete.función' + '\tfile:line'. Los VALORES de argumentos del stack
//     se descartan (el runtime los imprime como direcciones/hex: pueden
//     referenciar contenido en memoria) y el home del usuario se redacta a
//     '~' (las rutas de máquina no viajan al log más allá del datadir propio).
//   - JAMÁS contenido de transcript: el stack de Go no lleva contenido de
//     mensajes, y el redactado descarta argumentos y rutas de usuario; el
//     canario de privacidad (§9.2) barre este mismo archivo y seguiría
//     atrapando cualquier contenido que se colara.
//   - El log al sink es MEJOR ESFUERZO: si el datadir no se puede resolver
//     (raro) el pánico queda en stderr igualmente — nunca silencio total.
package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"agentwatch/internal/logging"
	"agentwatch/internal/paths"
)

// panicExitCode es el exit code de un pánico no recuperado (BSD sysexits
// EX_SOFTWARE: error interno del software). No colisiona con 0/1/2/3 (§7).
const panicExitCode = 70

// panicStackFrames: tramas del stack que se conservan (el resto se recorta:
// lo que interesa diagnosticar es la trama del pánico, no toda la pila).
const panicStackFrames = 12

// ReportPanic escribe el pánico al sink del datadir (mejor esfuerzo) y a
// stderr, y devuelve el exit code (panicExitCode). stack es debug.Stack() del
// recover de main.
func ReportPanic(rec any, stack []byte) int {
	msg := fmt.Sprintf("%v", rec)
	stk := redactStack(stack)
	fmt.Fprintf(os.Stderr, "panic: %s\n%s\n", msg, stk)
	if ps, err := paths.Default(); err == nil {
		if sink, lerr := logging.Open(filepath.Join(ps.Datadir, "agentwatch.log"),
			logging.Options{Stderr: false, Level: "error"}); lerr == nil {
			sink.Logger().Error("panic: pánico no recuperado — el daemon murió de forma abrupta (Encargo 6: no en silencio)",
				"panic", msg, "stack", stk, "pid", os.Getpid())
			sink.Close()
		}
	}
	return panicExitCode
}

// redactStack reduce el stack de Go a la política §6.2 (ver arriba): tramas
// 'paquete.función' + file:line, sin valores de argumentos, home → ~.
func redactStack(stack []byte) string {
	home, _ := os.UserHomeDir()
	redact := func(s string) string {
		if home != "" {
			s = strings.ReplaceAll(s, home, "~")
		}
		return s
	}
	var out []string
	frames := 0
	for _, raw := range strings.Split(string(stack), "\n") {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		switch {
		case strings.HasPrefix(t, "goroutine "):
			out = append(out, redact(t))
		case strings.HasPrefix(line, "\t"):
			// Línea de archivo de la trama actual: "file:line +0x…" →
			// conservamos file:line (la dirección hex no aporta diagnóstico).
			if i := strings.Index(t, " +0x"); i >= 0 {
				t = t[:i]
			}
			out = append(out, "\t"+redact(t))
		default:
			// Trama nueva "paquete.func(args)" → se descartan los argumentos
			// (valores del runtime: jamás contenido, §6.2).
			if frames >= panicStackFrames {
				out = append(out, "\t…")
				break
			}
			frames++
			if i := strings.Index(t, "("); i >= 0 {
				t = t[:i] + "(...)"
			}
			out = append(out, redact(t))
		}
	}
	return strings.Join(out, "\n")
}
