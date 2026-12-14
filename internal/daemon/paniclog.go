// Recover del pánico en los GOROUTINES del daemon (Encargo 6, revisión de la
// revisión req 3): consumeEvents y los tickers corren en su PROPIA pila — el
// `defer recover` de main (cmd/mirlum) NO se ejecuta para ellos (un
// panic en goroutine B no invoca los deferred de main) → el proceso moría
// con exit 2 stderr-only y el requisito "el daemon no muere en silencio"
// quedaba parcial justo en el goroutine donde ocurren los panics históricos
// (la regresión del ticker que motivó el stopMu de conStop).
//
// La política es LA MISMA de §6.2 (internal/paniclog, compartida con
// ReportPanic de main): mensaje + stack redactados al log del sink y a
// stderr, y el proceso termina con exit 70. El recover no puede reanudar el
// goroutine: el reporte va AL SINK YA ABIERTO del daemon (el de
// <datadir>/mirlum.log — d.log, también en tests con datadir inyectado;
// el reporte de main abre el suyo, pero aquí el sink correcto ya existe).
package daemon

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/duvango/mirlum/internal/paniclog"
)

// conRecover corre fn en el goroutine ACTUAL con recover del pánico: el
// caller lo lanza con `go d.conRecover(nombre, fn)`. Un pánico en fn se
// reporta con la política §6.2 (panicDeGoroutine) y el proceso termina con
// exit 70 — el goroutine NO se reanuda (no hay forma segura: el pánico deja
// el estado del daemon indeterminado; "no muere en silencio" significa
// muerte DOCUMENTADA, no zombi).
//
// nombre es el del componente (consumeEvents, ticker de reconciliación, …)
// para que el log diga DÓNDE murió.
func (d *Daemon) conRecover(nombre string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			d.panicDeGoroutine(nombre, r, debug.Stack())
		}
	}()
	fn()
}

// panicDeGoroutine reporta el pánico y TERMINA el proceso con exit 70
// (paniclog.ExitCode; como ReportPanic no sale sola, aquí sí os.Exit — el
// recover no puede devolver el control). El log al sink del daemon es mejor
// esfuerzo (un sink ya cerrado por cleanup no bloquea la salida: stderr y
// exit 70 salen igualmente — nunca silencio total, §6.2).
func (d *Daemon) panicDeGoroutine(nombre string, r any, stk []byte) {
	msg := paniclog.Message(fmt.Sprintf("%v", r))
	st := paniclog.Stack(stk)
	paniclog.Write(os.Stderr, msg, st)
	if d.log != nil {
		d.log.Logger().Error(
			"panic: pánico no recuperado en el goroutine "+nombre+" — el daemon murió de forma abrupta (Encargo 6: no en silencio)",
			"panic", msg, "stack", st, "pid", os.Getpid())
	}
	os.Exit(paniclog.ExitCode)
}
