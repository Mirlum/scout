package cli

// Encargo 6 (req 5): la cabecera de status y el check de doctor con la caída
// del daemon y la supervisión; y la salida del comando nuevo service status.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/daemon"
	"github.com/duvango/mirlum/internal/paths"
)

// TestTextoCabeceraEncargo6 (req 5): la cabecera de status añade cuánto lleva
// caído el daemon (fuente honesta: última escritura del buffer) y la
// supervisión.
func TestTextoCabeceraEncargo6(t *testing.T) {
	nowMS := time.Now().UnixMilli()
	caida := nowMS - int64(90*time.Second/time.Millisecond)
	sal := SaludDaemon{
		Probe:        probeOrfano(),
		Running:      false,
		LastSampleMS: caida,
		NowMS:        nowMS,
		StaleAfter:   5 * time.Minute,
		DownSinceMS:  caida,
		Supervision:  &SupervisionInfo{Sondeada: true, Detail: "sin tarea programada"},
	}
	txt := sal.TextoCabecera()
	if !strings.Contains(txt, "lleva caída desde hace") {
		t.Fatalf("cabecera sin la caída (Encargo 6 req 5): %s", txt)
	}
	if !strings.Contains(txt, "última escritura del buffer") {
		t.Fatalf("cabecera sin declarar la fuente de la estimación (honestidad): %s", txt)
	}
	if !strings.Contains(txt, "supervisión: no instalada") {
		t.Fatalf("cabecera sin la supervisión: %s", txt)
	}
	if !strings.Contains(txt, "corre `mirlum install`") {
		t.Fatalf("el aviso de supervisión debe ser accionable: %s", txt)
	}

	// Daemon vivo: supervisión instalada y SIN aviso de caída.
	salVivo := SaludDaemon{
		Probe:       probeVivo(),
		Running:     true,
		NowMS:       nowMS,
		StaleAfter:  5 * time.Minute,
		Supervision: &SupervisionInfo{Sondeada: true, Installed: true, Restart: true},
	}
	txtVivo := salVivo.TextoCabecera()
	if strings.Contains(txtVivo, "lleva caída") {
		t.Fatalf("con daemon vivo la cabecera NO debe anunciar caída: %s", txtVivo)
	}
	if !strings.Contains(txtVivo, "supervisión: instalada (reinicio automático)") {
		t.Fatalf("cabecera viva sin la supervisión: %s", txtVivo)
	}
	// Sin sondear: la cabecera NO dice nada de supervisión (nil = honesto).
	salNulo := SaludDaemon{Probe: probeVivo(), Running: true, NowMS: nowMS}
	if strings.Contains(salNulo.TextoCabecera(), "supervisión") {
		t.Fatalf("supervisión no sondeada no debe aparecer: %s", salNulo.TextoCabecera())
	}
}

// TestDoctorCheckSupervision (req 5): el check nuevo de doctor.
func TestDoctorCheckSupervision(t *testing.T) {
	ps := paths.PathSet{DaemonLock: filepath.Join(t.TempDir(), "daemon.lock")}

	// Instalada con reinicio → OK.
	b := &checkBuilder{}
	sal := SaludDaemon{Supervision: &SupervisionInfo{Sondeada: true, Installed: true, Restart: true, Detail: "tarea ok"}}
	checkSupervision(b, ps, sal)
	if c := stepState(b, "estado"); c != CheckOK {
		t.Fatalf("instalada con reinicio → %s (want OK)", c)
	}

	// Sin supervisión, con lock previo (hubo daemon) → WARN accionable.
	os.WriteFile(ps.DaemonLock, []byte("PID 1 2026-01-01T00:00:00Z\n"), 0o600)
	b2 := &checkBuilder{}
	sal2 := SaludDaemon{Supervision: &SupervisionInfo{Sondeada: true, Detail: "sin tarea"}}
	checkSupervision(b2, ps, sal2)
	c2 := b2.checks[0]
	if c2.State != CheckWARN || !strings.Contains(c2.Detail, "mirlum install") {
		t.Fatalf("sin supervisión y con daemon previo → %+v (want WARN accionable)", c2)
	}

	// Sin supervisión y SIN rastro de daemon → INFO (estado legítimo).
	b3 := &checkBuilder{}
	os.Remove(ps.DaemonLock)
	checkSupervision(b3, ps, sal2)
	if b3.checks[0].State != CheckINFO {
		t.Fatalf("sin daemon previo y sin supervisión → %s (want INFO)", b3.checks[0].State)
	}
}

// probeOrfano devuelve el sondeo de un lock huérfano sintético.
func probeOrfano() daemon.LockProbe {
	return daemon.LockProbe{
		Path:      "daemon.lock",
		Exists:    true,
		HolderPID: 999999,
	}
}

// probeVivo devuelve el sondeo de un lock poseído por el daemon.
func probeVivo() daemon.LockProbe {
	return daemon.LockProbe{Path: "daemon.lock", Exists: true, Held: true, HolderPID: 4242, PIDAlive: true, HolderIdentity: true}
}

// stepState busca el check por nombre y devuelve su estado (helper local).
func stepState(b *checkBuilder, name string) CheckState {
	for _, c := range b.checks {
		if c.Name == name {
			return c.State
		}
	}
	return ""
}

// TestServiceStatusRegistrado: el comando nuevo está en el root (cobra) con
// su help accionable (Encargo 6: SOLO este comando es nuevo — no duplica
// install/uninstall).
func TestServiceStatusRegistrado(t *testing.T) {
	var out bytes.Buffer
	root := NewRootCmd()
	root.SetOut(&out)
	root.SetArgs([]string{"service", "status", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"service status", "supervisión", "mirlum install"} {
		if !strings.Contains(got, want) {
			t.Fatalf("help de service status sin %q:\n%s", want, got)
		}
	}
}

// TestServiceStatusRender (req 4): la salida del comando nuevo (tabla + JSON)
// con una vista CONSTRUIDA (el sondeo real del host no se fija en test).
func TestServiceStatusRender(t *testing.T) {
	v := ServiceStatusView{
		GeneratedAtMS:   time.Now().UnixMilli(),
		Supervision:     SupervisionInfo{Sondeada: true, Installed: true, Restart: true, Detail: "tarea con reinicio"},
		Daemon:          DaemonStatus{Running: false, Reason: "lock huérfano: el PID 999999 del lock está muerto → daemon_not_running (C1)"},
		DownSinceMS:     time.Now().UnixMilli() - 60_000,
		NowMS:           time.Now().UnixMilli(),
		ContractVersion: ContractVersion,
	}
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	renderServiceStatus(f, v, false)
	b, _ := os.ReadFile(f.Name())
	out := string(b)
	for _, want := range []string{
		"service status",
		"supervisión: instalada (reinicio automático)",
		"daemon_not_running",
		"lleva caída desde",
		"última escritura del buffer",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("salida de service status sin %q:\n%s", want, out)
		}
	}

	// --json: la vista sale codificada completa.
	f2, _ := os.CreateTemp(t.TempDir(), "out")
	defer f2.Close()
	renderServiceStatus(f2, v, true)
	b2, _ := os.ReadFile(f2.Name())
	if !bytes.Contains(b2, []byte(`"supervision"`)) || !bytes.Contains(b2, []byte(`"restart_on_failure": true`)) {
		t.Fatalf("--json de service status incompleto:\n%s", b2)
	}
}
