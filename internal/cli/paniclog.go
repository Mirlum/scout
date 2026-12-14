// ReportPanic (Encargo 6, req 3): recover de main — el daemon no muere en
// silencio. Un pánico no recuperado se escribe AL LOG del sink
// (<datadir>/mirlum.log) y a stderr, y el proceso termina con exit 70
// (BSD sysexits EX_SOFTWARE), distinto de los exit codes semánticos 0/1/2/3
// del §7.
//
// La POLÍTICA de logging del pánico (§6.2: mensaje + stack REDUCIDO y
// redactado, sink mejor esfuerzo) vive en internal/paniclog — compartida con
// el recover de los GOROUTINES del daemon (revisión del Encargo 6: un pánico
// en un goroutine no invoca los deferred de main y necesita el mismo
// reporte; internal/cli importa internal/daemon, así que el núcleo no puede
// vivir aquí sin ciclo de import).
package cli

import "github.com/duvango/mirlum/internal/paniclog"

// ReportPanic escribe el pánico al sink del datadir (mejor esfuerzo) y a
// stderr, y devuelve el exit code (paniclog.ExitCode = 70). DELEGA en
// internal/paniclog (política §6.2 compartida). stack es debug.Stack() del
// recover de main.
//
// NO llama os.Exit por sí misma — documentado (revisión del Encargo 6):
// devuelve el código y es el CALLER quien termina con os.Exit (main.go lo
// hace dentro de su recover; el wrapper de los goroutines del daemon igual).
func ReportPanic(rec any, stack []byte) int {
	return paniclog.Report(rec, stack)
}
