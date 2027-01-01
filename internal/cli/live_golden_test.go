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

	"github.com/mirlum/scout/internal/daemon"
)

var updateGolden = flag.Bool("update", false, "regenera los golden frames del --live (Encargo 8)")

// vistaGolden construye la vista del fixture: 3 sesiones raíz (una con hija
// anidada) cubriendo OK / WARNING / UNKNOWN-stale — con el ÚLTIMO ESTADO
// CONOCIDO atenuado en la fila UNKNOWN (Encargo 8, req 6) — y el registro
// con un evento real (transición de estado, req 5 del punto 4).
func goldenView(base time.Time) (*StatusView, []liveEvent) {
	baseMS := base.UnixMilli()
	okSession := &AgentStatus{
		AgentID: "opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5F", Harness: "opencode",
		State: "OK", Reason: "actividad_reciente", Confidence: "measured",
		Model: "qwen3-coder-30b", TokensWindow: 11_600, CostWindow: 0.0123, HasCost: true,
		DisplayName: "mi-proyecto b3f5F", WorkDir: "/work/mi-proyecto",
		Agent:        "build", // v1.17: la etiqueta humana lleva el agente que corrió la sesión
		LastSampleMS: baseMS - 40_000, LastSeenMS: baseMS - 40_000,
	}
	terapp := &AgentStatus{
		AgentID: "opencode:opencode.db:ses_terapp00000ffeLb15gxl", Harness: "opencode",
		State: "WARNING", Reason: "sin procesos vivos", Confidence: "estimated",
		Model: "qwen3-coder-30b", TokensWindow: 940, CostWindow: 0, HasCost: true,
		DisplayName: "terapp 15gxl", WorkDir: "/work/terapp",
		Agent:        "plan",
		LastSampleMS: baseMS - 90_000, LastSeenMS: baseMS - 90_000,
		Children: []*AgentStatus{{
			AgentID: "opencode:opencode.db:ses_hija00000ffeLb7d2c1", Harness: "opencode",
			State: "OK", Reason: "actividad_reciente", Confidence: "measured",
			Model: "qwen3-coder-30b", TokensWindow: 3_400,
			DisplayName: "planificador 7d2c1", WorkDir: "/work/terapp",
			Agent:        "general",
			LastSampleMS: baseMS - 60_000, LastSeenMS: baseMS - 60_000,
		}},
	}
	// Sesión vieja: UNKNOWN stale EN LECTURA (C1) — el último estado
	// conocido ("OK") viaja en PrevEstado SOLO para la presentación
	// atenuada de la tabla (Encargo 8, req 6; el --json no cambia).
	stale := &AgentStatus{
		AgentID: "opencode:opencode.db:ses_histrica00ffeLb9f2a1", Harness: "opencode",
		State: "UNKNOWN", Reason: "stale", Confidence: "measured",
		Model: "qwen3-coder-30b", TokensWindow: 0,
		DisplayName: "proyecto-historico 9f2a1", WorkDir: "/work/proyecto-historico",
		Agent:         "build",
		PreviousState: "OK",
		LastSampleMS:  baseMS - 20*int64(time.Hour.Milliseconds()), LastSeenMS: baseMS - 20*int64(time.Hour.Milliseconds()),
	}
	view := &StatusView{
		GeneratedAtMS:   baseMS,
		WindowMS:        (24 * time.Hour).Milliseconds(),
		LastSampleMS:    baseMS - 40_000,
		Agents:          []*AgentStatus{okSession, terapp, stale},
		ContractVersion: ContractVersion,
	}
	view.Summary.ByState = map[string]int{"OK": 2, "WARNING": 1, "UNKNOWN": 1, "CRITICAL": 0}
	view.Summary.Agents = 3
	view.Summary.Children = 1
	view.Summary.Tokens = 11_600 + 940 + 3_400
	view.Summary.Cost = 0.0123
	view.Summary.HasCost = true
	evts := []liveEvent{{
		ContractVersion: ContractVersion,
		AtMS:            baseMS - 4_000, Type: "estado",
		AgentID: terapp.AgentID, Harness: "opencode", DisplayName: "terapp 15gxl",
		From: "OK", To: "WARNING", Reason: "sin procesos vivos",
	}}
	return view, evts
}

func TestLiveGoldenFrames(t *testing.T) {
	// Reloj FIJO: todas las edades del frame son deterministas.
	base := time.Unix(1_765_000_000, 0).UTC()
	view, evts := goldenView(base)
	health := DaemonHealth{
		Probe:        daemon.LockProbe{Exists: true, HolderPID: 999999, PIDAlive: true},
		Running:      true,
		LastSampleMS: view.LastSampleMS,
		StaleAfter:   15 * time.Minute,
	}

	for _, width := range []int{60, 80, 120} {
		t.Run(fmt.Sprintf("%d-col", width), func(t *testing.T) {
			var buf bytes.Buffer
			lv := &liveView{
				opts:       StatusOptions{Clock: fixedClock(base)},
				window:     24 * time.Hour,
				interval:   2 * time.Second,
				screen:     &liveScreen{out: &buf, tty: true},
				size:       func() (int, int) { return width, 30 },
				now:        func() time.Time { return base },
				prev:       view,
				lastHealth: health,
				latest:     base,
				events:     evts,
			}
			lv.renderFrame(base, view, nil)
			got := buf.String()

			// Garantías estructurales del Encargo 8: sin scroll posible
			// (alto-1 líneas, incluido el \r\n final que NO desplaza) y
			// ninguna línea más ancha que la terminal (los ANSI no cuentan).
			lines := strings.Split(strings.TrimSuffix(got, frameNL+seqClearBelow), "\r\n")
			if len(lines) > 29 {
				t.Errorf("frame de %d líneas > viewport-1 (29): haría scroll", len(lines))
			}
			for i, l := range lines {
				if n := visibleLen(l); n > width {
					t.Errorf("línea %d mide %d > %d columnas: %q", i+1, n, width, l)
				}
			}

			path := filepath.Join("testdata", fmt.Sprintf("live-frame-%d.golden", width))
			if *updateGolden {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("golden %s ausente (regenera con -update): %v", path, err)
			}
			if got != string(want) {
				t.Errorf("golden frame %d-col NO coincide (regenera con -update si el cambio es legítimo):\n--- GOT ---\n%s\n--- WANT ---\n%s", width, got, want)
			}
		})
	}
}

// TestLiveDefinitionSections (v1.18/paso 4b): the AGENTS/SKILLS sections ride
// the --live frame from the PERSISTED occurrences (lv.defLines), budgeted so the
// frame NEVER exceeds the viewport (no scroll/residue — Assignment 8). With room
// they render; on a tight frame they YIELD (whole) before the summary; the state
// table and the footer always stay.
func TestLiveDefinitionSections(t *testing.T) {
	base := time.Unix(1_765_000_000, 0).UTC()
	view, evts := goldenView(base)
	health := DaemonHealth{
		Probe:        daemon.LockProbe{Exists: true, HolderPID: 999999, PIDAlive: true},
		Running:      true,
		LastSampleMS: view.LastSampleMS,
		StaleAfter:   15 * time.Minute,
	}
	defLines := []string{
		"",
		"── AGENTS ──────────────────────────",
		"  ND · declared — 9 waiting",
		"  managent · project — 8 in use (53 sessions)",
		"",
		"details: `scout definitions`",
	}
	mkView := func(height int, def []string) (string, int) {
		var buf bytes.Buffer
		lv := &liveView{
			opts: StatusOptions{Clock: fixedClock(base)}, window: 24 * time.Hour, interval: 2 * time.Second,
			screen: &liveScreen{out: &buf, tty: true}, size: func() (int, int) { return 100, height },
			now: func() time.Time { return base }, prev: view, lastHealth: health, latest: base,
			events: evts, defLines: def,
		}
		lv.renderFrame(base, view, evts)
		out := buf.String()
		lines := strings.Split(strings.TrimSuffix(out, frameNL+seqClearBelow), "\r\n")
		return out, len(lines)
	}

	t.Run("renders with room", func(t *testing.T) {
		out, n := mkView(40, defLines)
		if !strings.Contains(out, "── AGENTS ──") || !strings.Contains(out, "ND · declared") {
			t.Errorf("the sections are missing with room:\n%s", out)
		}
		if n > 39 {
			t.Errorf("frame of %d lines > 39 (would scroll)", n)
		}
	})

	t.Run("yields when tight", func(t *testing.T) {
		// A tight frame: the sections YIELD (whole) before the summary; the
		// frame still never exceeds the viewport.
		out, n := mkView(12, defLines)
		if strings.Contains(out, "── AGENTS ──") {
			t.Errorf("the sections should yield on a tight frame:\n%s", out)
		}
		if n > 11 {
			t.Errorf("frame of %d lines > 11 (would scroll)", n)
		}
	})

	t.Run("nil sections unchanged", func(t *testing.T) {
		// defLines=nil → the frame is EXACTLY the pre-v1.18 one (the goldens).
		out, n := mkView(30, nil)
		if strings.Contains(out, "── AGENTS ──") {
			t.Errorf("nil defLines rendered sections:\n%s", out)
		}
		if n > 29 {
			t.Errorf("frame of %d lines > 29", n)
		}
	})
}

// relojDe fija el reloj del StatusOptions a un instante constante.
type fixedClock time.Time

func (r fixedClock) Now() time.Time { return time.Time(r) }
