package cli

// Encargo 6 (revisión): `service status` propaga el error del sondeo del
// lock — un lock ILEGIBLE se reporta como "sondeo del lock no disponible"
// (la MISMA honestidad que doctor/status vía daemonStatusDe), no como
// "daemon caído": sin el error propagado, `sal, _ :=` lo descartaba y el
// estado del daemon salía como caído con el motivo del probe vacío/ambiguo.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/paths"
)

// TestServiceStatusProbeNoDisponible (revisión del Encargo 6): con un lock
// NO sondeable (un DIRECTORIO donde va el lockfile: ReadFile/OpenFile fallan
// sin IsNotExist → ProbeLock devuelve error, lock_probe.go), la línea del
// daemon de service status dice "sondeo del lock no disponible" — jamás
// afirma "caído" ni "vivo" (reporte honesto, ADR-0008).
func TestServiceStatusProbeNoDisponible(t *testing.T) {
	tmp := isolateInstallEnv(t)
	ps := paths.PathSet{
		Datadir:    tmp,
		Buffer:     filepath.Join(tmp, "buffer.db"),
		DaemonLock: filepath.Join(tmp, "daemon.lock"),
	}
	if err := os.MkdirAll(ps.DaemonLock, 0o755); err != nil {
		t.Fatal(err)
	}
	v := runServiceStatus(ps, config.Defaults())
	if v.Daemon.Running {
		t.Fatalf("sondeo no concluyente reportado como vivo: %+v", v.Daemon)
	}
	if !strings.Contains(v.Daemon.Reason, "sondeo del lock no disponible") {
		t.Fatalf("el lock ilegible no se reporta como sondeo no disponible:\n%s", v.Daemon.Reason)
	}
	if strings.Contains(v.Daemon.Reason, "daemon_not_running") {
		t.Fatalf("el lock ilegible se reporta como daemon caído (debe ser sondeo no disponible):\n%s", v.Daemon.Reason)
	}
	// El estado del check es WARN (doctor usa WARN para el sondeo erróneo:
	// coherencia de honestidad entre comandos).
	if st := serviceDaemonState(v); st != CheckWARN {
		t.Fatalf("estado del check con sondeo no disponible = %v (want WARN)", st)
	}
	// La tabla renderiza el motivo honesto.
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	renderServiceStatus(f, v, false)
	b, _ := os.ReadFile(f.Name())
	if out := string(b); !strings.Contains(out, "sondeo del lock no disponible") {
		t.Fatalf("tabla de service status sin el motivo honesto:\n%s", out)
	}
}
