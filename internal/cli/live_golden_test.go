package cli

// Golden frames del --live (Encargo 8 — aceptación): el frame COMPLETO que
// renderFrame produce con contenido realista del fixture (sesiones de
// opencode con nombre legible y ubicación, los cuatro estados del contrato
// §1.5 con sus motivos, hijos anidados, un evento del registro y el último
// estado conocido atenuado del daemon caído) a 60, 80 y 120 columnas.
//
// Los frames se capturan SIN color (deterministas; el color se testea en
// color_test.go y live_test.go con la mecánica única del punto 2) y con
// reloj FIJO: cada edad y cada recorte son estables. El test verifica, además
// de la igualdad byte a byte, las dos garantías estructurales del Encargo 8:
// el frame jamás excede la altura de la terminal (alto-1) y ninguna línea
// excede el ancho (los ANSI no cuentan).
//
// Regeneración: `go test ./internal/cli -run TestLiveGoldenFrames -update`.

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/daemon"
)

var updateGolden = flag.Bool("update", false, "regenera los golden frames del --live (Encargo 8)")

// vistaGolden construye la vista del fixture: 3 sesiones raíz (una con hija
// anidada) cubriendo OK / WARNING / UNKNOWN-stale — con el ÚLTIMO ESTADO
// CONOCIDO atenuado en la fila UNKNOWN (Encargo 8, req 6) — y el registro
// con un evento real (transición de estado, req 5 del punto 4).
func vistaGolden(base time.Time) (*StatusView, []eventoVivo) {
	baseMS := base.UnixMilli()
	okSes := &AgentStatus{
		AgentID: "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5F", Harness: "opencode",
		Estado: "OK", Reason: "actividad_reciente", Confidence: "measured",
		Model: "qwen3-coder-30b", TokensWindow: 11_600, CostWindow: 0.0123, HasCost: true,
		DisplayName: "mi-proyecto b3f5F", WorkDir: "C:/Users/Casa/proyectos/mi-proyecto",
		LastSampleMS: baseMS - 40_000, LastSeenMS: baseMS - 40_000,
	}
	terapp := &AgentStatus{
		AgentID: "opencode:opencode.db:ses_terapp00000ffeLb15gxl", Harness: "opencode",
		Estado: "WARNING", Reason: "sin procesos vivos", Confidence: "estimated",
		Model: "qwen3-coder-30b", TokensWindow: 940, CostWindow: 0, HasCost: true,
		DisplayName: "terapp 15gxl", WorkDir: "C:/Users/Casa/proyectos/terapp",
		LastSampleMS: baseMS - 90_000, LastSeenMS: baseMS - 90_000,
		Children: []*AgentStatus{{
			AgentID: "opencode:opencode.db:ses_hija00000ffeLb7d2c1", Harness: "opencode",
			Estado: "OK", Reason: "actividad_reciente", Confidence: "measured",
			Model: "qwen3-coder-30b", TokensWindow: 3_400,
			DisplayName: "planificador 7d2c1", WorkDir: "C:/Users/Casa/proyectos/terapp",
			LastSampleMS: baseMS - 60_000, LastSeenMS: baseMS - 60_000,
		}},
	}
	// Sesión vieja: UNKNOWN stale EN LECTURA (C1) — el último estado
	// conocido ("OK") viaja en PrevEstado SOLO para la presentación
	// atenuada de la tabla (Encargo 8, req 6; el --json no cambia).
	stale := &AgentStatus{
		AgentID: "opencode:opencode.db:ses_histrica00ffeLb9f2a1", Harness: "opencode",
		Estado: "UNKNOWN", Reason: "stale", Confidence: "measured",
		Model: "qwen3-coder-30b", TokensWindow: 0,
		DisplayName: "proyecto-historico 9f2a1", WorkDir: "C:/Users/Casa/proyectos/proyecto-historico",
		PrevEstado:   "OK",
		LastSampleMS: baseMS - 20*int64(time.Hour.Milliseconds()), LastSeenMS: baseMS - 20*int64(time.Hour.Milliseconds()),
	}
	view := &StatusView{
		GeneratedAtMS:   baseMS,
		WindowMS:        (24 * time.Hour).Milliseconds(),
		LastSampleMS:    baseMS - 40_000,
		Agents:          []*AgentStatus{okSes, terapp, stale},
		ContractVersion: ContractVersion,
	}
	view.Summary.ByEstado = map[string]int{"OK": 2, "WARNING": 1, "UNKNOWN": 1, "CRITICAL": 0}
	view.Summary.Agents = 3
	view.Summary.Children = 1
	view.Summary.Tokens = 11_600 + 940 + 3_400
	view.Summary.Cost = 0.0123
	view.Summary.HasCost = true
	evts := []eventoVivo{{
		ContractVersion: ContractVersion,
		AtMS:            baseMS - 4_000, Tipo: "estado",
		AgenteID: terapp.AgentID, Harness: "opencode", DisplayName: "terapp 15gxl",
		De: "OK", A: "WARNING", Motivo: "sin procesos vivos",
	}}
	return view, evts
}

func TestLiveGoldenFrames(t *testing.T) {
	// Reloj FIJO: todas las edades del frame son deterministas.
	base := time.Unix(1_765_000_000, 0).UTC()
	view, evts := vistaGolden(base)
	sal := SaludDaemon{
		Probe:        daemon.LockProbe{Exists: true, HolderPID: 999999, PIDAlive: true},
		Running:      true,
		LastSampleMS: view.LastSampleMS,
		StaleAfter:   15 * time.Minute,
	}

	for _, ancho := range []int{60, 80, 120} {
		t.Run(fmt.Sprintf("%d-col", ancho), func(t *testing.T) {
			var buf bytes.Buffer
			lv := &liveVista{
				opts:     StatusOptions{Clock: relojDe(base)},
				window:   24 * time.Hour,
				interval: 2 * time.Second,
				screen:   &liveScreen{out: &buf, tty: true},
				tam:      func() (int, int) { return ancho, 30 },
				now:      func() time.Time { return base },
				prev:     view,
				ultSal:   sal,
				ultimos:  base,
				eventos:  evts,
			}
			lv.renderFrame(base, view, nil)
			got := buf.String()

			// Garantías estructurales del Encargo 8: sin scroll posible
			// (alto-1 líneas, incluido el \r\n final que NO desplaza) y
			// ninguna línea más ancha que la terminal (los ANSI no cuentan).
			linhas := strings.Split(strings.TrimSuffix(got, frameNL+seqClearBelow), "\r\n")
			if len(linhas) > 29 {
				t.Errorf("frame de %d líneas > viewport-1 (29): haría scroll", len(linhas))
			}
			for i, l := range linhas {
				if n := visibleLen(l); n > ancho {
					t.Errorf("línea %d mide %d > %d columnas: %q", i+1, n, ancho, l)
				}
			}

			ruta := filepath.Join("testdata", fmt.Sprintf("live-frame-%d.golden", ancho))
			if *updateGolden {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ruta, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(ruta)
			if err != nil {
				t.Fatalf("golden %s ausente (regenera con -update): %v", ruta, err)
			}
			if got != string(want) {
				t.Errorf("golden frame %d-col NO coincide (regenera con -update si el cambio es legítimo):\n--- GOT ---\n%s\n--- WANT ---\n%s", ancho, got, want)
			}
		})
	}
}

// relojDe fija el reloj del StatusOptions a un instante constante.
type relojDe time.Time

func (r relojDe) Now() time.Time { return time.Time(r) }
