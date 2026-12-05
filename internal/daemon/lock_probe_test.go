package daemon

// Tests del sondeo del lock desde la CLI (paso 5, C1/C2): ProbeLock NO toma
// el lock — lo SONDEA (LOCK_EX|LOCK_NB y soltar). El PID dentro del archivo
// permite distinguir stale (lock vivo, muestra vieja) de
// daemon_not_running (PID muerto o lock huérfano).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeLockSinArchivo(t *testing.T) {
	p, err := ProbeLock(filepath.Join(t.TempDir(), "daemon.lock"))
	if err != nil {
		t.Fatalf("ProbeLock sin archivo: %v", err)
	}
	if p.Exists || p.Held || p.HolderPID != 0 {
		t.Fatalf("ProbeLock sin archivo = %+v, want Exists=false, Held=false, HolderPID=0", p)
	}
	if p.Running() {
		t.Fatal("Running()=true sin archivo de lock (C1)")
	}
}

func TestProbeLockHuerfano(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.lock")
	// Lock huérfano: archivo CON PID muerto, lock NO tomado (writeHolder
	// queda como registro tras release, C2).
	if err := os.WriteFile(path, []byte("PID 999999 2026-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := ProbeLock(path)
	if err != nil {
		t.Fatalf("ProbeLock: %v", err)
	}
	if !p.Exists || p.Held {
		t.Fatalf("ProbeLock = %+v, want Exists=true, Held=false", p)
	}
	if p.HolderPID != 999999 {
		t.Fatalf("HolderPID=%d, want 999999", p.HolderPID)
	}
	if p.PIDAlive {
		t.Fatal("PIDAlive=true para un PID muerto (999999): la lectura no puede distinguir stale de daemon_not_running (C1)")
	}
	if !strings.Contains(p.ReasonText(), "daemon_not_running") {
		t.Fatalf("ReasonText=%q sin el motivo del contrato (C1)", p.ReasonText())
	}
}

func TestProbeLockHeldPorProcesoVivo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.lock")
	l, err := acquireLock(path)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	p, err := ProbeLock(path)
	if err != nil {
		t.Fatalf("ProbeLock con lock tomado: %v", err)
	}
	if !p.Held {
		t.Fatalf("ProbeLock con lock tomado = %+v, want Held=true (C2: el kernel libera al morir, un proceso vivo lo posee)", p)
	}
	if p.HolderPID != os.Getpid() {
		t.Fatalf("HolderPID=%d, want %d (PID dentro del archivo, §1.4)", p.HolderPID, os.Getpid())
	}
	if !p.PIDAlive {
		t.Fatal("PIDAlive=false para el proceso del propio test")
	}
	if p.Running() != true {
		t.Fatal("Running()=false con lock tomado (C1)")
	}
	if !strings.Contains(p.ReasonText(), "vivo") {
		t.Fatalf("ReasonText=%q sin la señal de daemon vivo (C1)", p.ReasonText())
	}
	// El sondeo SUELTA: tras liberar el holder, una nueva adquisición debe
	// lograrlo (ProbeLock jamás conserva el lock del daemon, C2/D5).
	l.release()
	l2, err := acquireLock(path)
	if err != nil {
		t.Fatalf("ProbeLock dejó el lock tomado (C2): %v", err)
	}
	l2.release()
}

func TestParseHolderPID(t *testing.T) {
	cases := []struct {
		line string
		want int
	}{
		{"PID 1234 2026-01-01T00:00:00Z\n", 1234},
		{"PID 42 2026-12-04T10:00:00+01:00", 42},
		{"", 0},
		{"basura", 0},
		{"PID abc fecha", 0},
	}
	for _, c := range cases {
		if got := parseHolderPID(c.line); got != c.want {
			t.Errorf("parseHolderPID(%q) = %d, want %d", c.line, got, c.want)
		}
	}
}
