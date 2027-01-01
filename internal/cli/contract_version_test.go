// Tests de `contract_version` en todo `--json` (paso 2, RF-0.11/RNF-08):
// todas las superficies de salida JSON declaran contract_version = la
// constante ContractVersion (1.1 desde v1.17 — clave aditiva `agent`),
// independiente del schema_version del buffer. Cubre las 6 superficies de
// verdad: status (caliente y frío), service status, doctor, install/
// uninstall, export (cabecera) y --live (por evento).
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/store"
)

// cvLeido decodifica cualquier objeto JSON y devuelve el valor de
// contract_version (o "" si falta).
func cvRead(t *testing.T, data []byte) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("salida no es JSON: %v\n%s", err, data)
	}
	v, _ := m["contract_version"].(string)
	return v
}

func cvRequires(t *testing.T, name string, data string) {
	t.Helper()
	if got := cvRead(t, []byte(data)); got != ContractVersion {
		t.Fatalf("%s: contract_version = %q, want %q\n%s", name, got, ContractVersion, data)
	}
}

// ---------------------------------------------------------------- status --json

// TestContractVersionStatusJSON: camino caliente con buffer — contract_version
// sale SIEMPRE en el --json de status.
func TestContractVersionStatusJSON(t *testing.T) {
	ps := tmpPathSet(t)
	now := time.Now().UnixMilli()
	writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:s1", "opencode", "", now)},
		[]model.Sample{sampleOf("a:root:s1", now, model.EstadoOK, "actividad", 100, nil)})
	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	exit, view, js, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true})
	if exit != 0 {
		t.Fatalf("exit=%d", exit)
	}
	if view.ContractVersion != ContractVersion {
		t.Fatalf("StatusView.ContractVersion = %q, want %q", view.ContractVersion, ContractVersion)
	}
	cvRequires(t, "status --json (caliente)", js)
}

// TestContractVersionStatusJSONCaminoFrio: sin buffer → barrido frío; el
// --json del camino frío declara contract_version también (ColdPath: true).
func TestContractVersionStatusJSONColdPath(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "doble-mundo")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(src, "opencode.db"+suffix))
		if err != nil {
			t.Fatalf("fixture doble-mundo no instalable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dst, "opencode.db"+suffix), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	exit, view, js, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true})
	if exit != 3 {
		t.Fatalf("exit=%d, want 3 (camino frío completo UNKNOWN)", exit)
	}
	if !view.ColdPath {
		t.Fatalf("ColdPath=false, want true (camino frío)")
	}
	if view.ContractVersion != ContractVersion {
		t.Fatalf("StatusView.ContractVersion = %q, want %q", view.ContractVersion, ContractVersion)
	}
	cvRequires(t, "status --json (frío)", js)
}

// ---------------------------------------------------------------- service status --json

// TestContractVersionServiceStatusJSON: `service status --json` declara
// contract_version. Ejecuta la ruta real (runServiceStatus) en lugar de
// construir el struct a mano, para que detecte si el campo deja de
// asignarse en la construcción.
func TestContractVersionServiceStatusJSON(t *testing.T) {
	ps := tmpPathSet(t)
	v := runServiceStatus(ps, defaultCfg())
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	renderServiceStatus(f, v, true)
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	cvRequires(t, "service status --json", string(b))
}

// ---------------------------------------------------------------- doctor --json

// TestContractVersionDoctorJSON: `doctor --json` declara contract_version.
func TestContractVersionDoctorJSON(t *testing.T) {
	ps := tmpPathSet(t)
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{JSON: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) == 0 {
		t.Fatal("sin checks")
	}
	out := captureStdout(t, func() { renderDoctor(os.Stdout, checks, DoctorOptions{JSON: true}) })
	cvRequires(t, "doctor --json", out)
}

// ---------------------------------------------------------------- install / uninstall --json

// TestContractVersionInstallUninstallJSON: install y uninstall declaran
// contract_version en su mapa de pasos --json.
func TestContractVersionInstallUninstallJSON(t *testing.T) {
	steps := []Check{
		{Name: "dir", State: CheckOK, Detail: "directorio de datos OK"},
		{Name: "tarea", State: CheckOK, Detail: "tarea programada instalada"},
	}
	for _, cmd := range []string{"install", "uninstall"} {
		out := captureStdout(t, func() { renderSteps(os.Stdout, cmd, steps, true, false) })
		cvRequires(t, cmd+" --json", out)
	}

	// Ruta REAL del comando uninstall (RunE → runUninstall → renderSteps):
	// con un entorno aislado y un nombre de tarea inexistente, la
	// desinstalación es idempotente (nada instalado, exit 0) y su salida
	// --json debe declarar el contrato. Así el test detecta que el comando
	// deje de pasar asJSON=true, no solo que renderSteps lo haga.
	t.Run("uninstall ruta real", func(t *testing.T) {
		isolateInstallEnv(t)
		root := NewRootCmd()
		root.SetArgs([]string{"uninstall", "--json", "--task-name", "scout-cv-inexistente"})
		out := captureStdout(t, func() {
			if err := root.Execute(); err != nil {
				t.Fatalf("uninstall --json: %v", err)
			}
		})
		cvRequires(t, "uninstall --json (ruta real)", out)
	})
}

// ---------------------------------------------------------------- export --json

// TestContractVersionExportJSON: el contrato va SOLO en la cabecera
// kind="export"; los registros de datos (kind="sample") NO lo repiten.
func TestContractVersionExportJSON(t *testing.T) {
	ps := tmpPathSet(t)
	buildExportBuffer(t, ps)
	out, err := exportRun(t, ps, ExportOptions{Format: "jsonl"})
	if err != nil {
		t.Fatalf("export jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 0 {
		t.Fatal("export sin líneas")
	}

	// Primera línea: cabecera kind="export" LLEVA contract_version.
	var header exportRecord
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatalf("la primera línea no es JSONL: %v\n%s", err, lines[0])
	}
	if header.Kind != "export" {
		t.Fatalf("la primera línea no es la cabecera export: kind=%q", header.Kind)
	}
	if header.ContractVersion != ContractVersion {
		t.Fatalf("cabecera export: contract_version = %q, want %q", header.ContractVersion, ContractVersion)
	}

	// Un registro de datos (kind="sample") NO lleva contract_version.
	var sampleSeen bool
	for _, line := range lines[1:] {
		var rec exportRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("línea no JSONL: %v\n%s", err, line)
		}
		if rec.Kind == "sample" {
			sampleSeen = true
			if rec.ContractVersion != "" {
				t.Fatalf("registro sample repite contract_version=%q (debe ir vacío; el contrato va en la cabecera)", rec.ContractVersion)
			}
			break
		}
	}
	if !sampleSeen {
		t.Fatal("no se encontró un registro kind=sample en el export")
	}
}

// ---------------------------------------------------------------- status --live --json

// TestContractVersionLiveJSON: cada evento de --live --json declara
// contract_version (stream de líneas, cada una autodescriptiva).
func TestContractVersionLiveJSON(t *testing.T) {
	ctx := context.Background()
	ps := tmpPathSet(t)
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	ck := &fakeClock{t: base}
	wr := writeBuffer(t, ps, liveAgents(base.UnixMilli()),
		[]model.Sample{sampleOf(liveAgent, base.Add(-time.Minute).UnixMilli(), model.EstadoOK, "actividad", 100, nil)})

	var out bytes.Buffer
	lv := &liveView{
		ps:       ps,
		cfg:      defaultCfg(),
		opts:     StatusOptions{Clock: ck, JSON: true},
		window:   24 * time.Hour,
		interval: 2 * time.Second,
		out:      &out,
		errw:     io.Discard,
		now:      ck.Now,
	}
	if err := lv.cycle(ctx); err != nil { // baseline: sin eventos
		t.Fatal(err)
	}
	ts := ck.t.Add(-time.Minute).UnixMilli()
	if err := wr.PersistCycle(ctx, liveAgents(ts),
		[]model.Sample{sampleOf(liveAgent, ts, model.EstadoCritical, "presupuesto agotado", 100, nil)},
		nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	ck.t = ck.t.Add(2 * time.Second)
	if err := lv.cycle(ctx); err != nil {
		t.Fatal(err)
	}
	lines := nonEmptyLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("want 1 línea de evento JSON, hay %d: %q", len(lines), out.String())
	}
	var e liveEvent
	if err := json.Unmarshal([]byte(lines[0]), &e); err != nil {
		t.Fatalf("la línea no es un objeto JSON: %v — %q", err, lines[0])
	}
	if e.ContractVersion != ContractVersion {
		t.Fatalf("evento live: contract_version = %q, want %q\n%s", e.ContractVersion, ContractVersion, lines[0])
	}
}

// ---------------------------------------------------------------- independencia de schema_version

// TestContractVersionIndependienteDeSchemaVersion: status --json devuelve
// contract_version = ContractVersion aunque el buffer declare otro
// schema_version (p. ej. "1.2"); el campo no se lee del buffer, es la
// constante del paquete.
func TestContractVersionIndependentOfSchemaVersion(t *testing.T) {
	ps := tmpPathSet(t)
	now := time.Now().UnixMilli()
	st := writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:s1", "opencode", "", now)},
		[]model.Sample{sampleOf("a:root:s1", now, model.EstadoOK, "actividad", 100, nil)})
	if err := st.SetMeta("schema_version", "1.2"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	// writeBuffer registra t.Cleanup para cerrar st; SetMeta ya persistió en
	// el meta, no hace falta cerrar explícitamente aquí.

	release := holdLockFile(t, ps.DaemonLock)
	defer release()

	_, view, js, _ := runStatusCaptured(t, ps, defaultCfg(), StatusOptions{JSON: true})
	if view.ContractVersion != ContractVersion {
		t.Fatalf("StatusView.ContractVersion = %q, want %q (aún con schema_version=1.2 en el buffer)",
			view.ContractVersion, ContractVersion)
	}
	cvRequires(t, "status --json con schema_version ajeno", js)
}

// buildExportBuffer está en export_test.go (mismo paquete).
// relojFalso, liveAgente, liveAgentes, holdLockFile, tmpPathSet, agentRow,
// sampleOf, nonEmptyLines están en status_test.go / live_test.go (mismo paquete).
