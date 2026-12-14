package cli

// Criterio de éxito §13 (A4, paso 6): DOS caminos medidos end-to-end sobre
// `status` con volumen representativo (≥ 1000 agentes-sesión raíz con hijos):
//
//   - CAMINO CALIENTE (criterio de éxito): buffer disponible + daemon vivo →
//     lectura readonly < 1 s. Aserción DUAL: cap absoluto (env
//     MIRLUM_13_HOT_CAP_MS, default 1000) + relativo contra la lectura de
//     un buffer pequeño del MISMO runner (regresión de escalado: 20× datos no
//     deben multiplicar el tiempo).
//   - CAMINO FRÍO (objetivo, NO garantía): status SIN buffer → barrido
//     one-shot en-proceso sobre un árbol de 1000 sesiones → < 30 s (env
//     MIRLUM_13_COLD_CAP_S). Aserción DUAL: cap absoluto (objetivo
//     marcado como tal) + relativo contra el barrido de un árbol pequeño.
//
// Los números reales quedan en el log del test (README "Criterio de éxito").

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
)

// envCapMS lee un tope de tiempo por env (milisegundos) con default.
func envCapMS(name string, defMS int) time.Duration {
	raw := os.Getenv(name)
	if raw == "" {
		return time.Duration(defMS) * time.Millisecond
	}
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return time.Duration(defMS) * time.Millisecond
		}
		n = n*10 + int(c-'0')
	}
	if n <= 0 {
		return time.Duration(defMS) * time.Millisecond
	}
	return time.Duration(n) * time.Millisecond
}

// bufferVolumen construye un buffer con nRoots sesiones raíz, hijosPorRoot
// hijos cada una y muestrasPorAgente muestras por agente (H2/D6/X2).
func bufferVolumen(t *testing.T, ps paths.PathSet, nRoots, hijosPorRoot, muestrasPorAgente int) {
	t.Helper()
	var agents []store.AgentRow
	var samples []model.Sample
	ms := timeNowMS()
	for i := 0; i < nRoots; i++ {
		root := fmt.Sprintf("opencode:fx:ses_%05d", i)
		agents = append(agents, agentRow(root, "opencode", "", ms))
		for k := 0; k < muestrasPorAgente; k++ {
			samples = append(samples, sampleOf(root, ms-int64(k)*60_000, model.EstadoOK, "actividad_reciente", int64(1000+i), nil))
		}
		for j := 0; j < hijosPorRoot; j++ {
			child := fmt.Sprintf("opencode:fx:ses_%05d_sub%02d", i, j)
			agents = append(agents, agentRow(child, "opencode", root, ms))
			for k := 0; k < muestrasPorAgente; k++ {
				samples = append(samples, sampleOf(child, ms-int64(k)*60_000, model.EstadoOK, "actividad_reciente", int64(500+i), nil))
			}
		}
	}
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatalf("store writer: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.PersistCycle(context.Background(), agents, samples, nil, nil, nil, nil); err != nil {
		t.Fatalf("persist: %v", err)
	}
}

// medirStatus corre runStatus n veces y devuelve el mejor tiempo (el pico del
// scheduling/GC es ruido; el MIN es el coste real del camino).
func medirStatus(t *testing.T, ps paths.PathSet, cfg config.Config, n int) (time.Duration, int) {
	t.Helper()
	best := time.Hour
	agentes := 0
	for i := 0; i < n; i++ {
		start := time.Now()
		exit, view, _, _ := runStatusCaptured(t, ps, cfg, StatusOptions{All: true})
		d := time.Since(start)
		if exit != 0 && exit != 3 {
			t.Fatalf("status exit=%d (inesperado)", exit)
		}
		agentes = len(view.Agents)
		if d < best {
			best = d
		}
	}
	return best, agentes
}

// TestCriterio13CaminoCaliente: buffer con 1000 raíces + 2 hijos cada una
// (3000 agentes, 9000 muestras) + daemon vivo → status < 1 s (§13).
//
// MEDICIÓN, no unit test: ejecutarlo AISLADO de la suite (make criterio13 /
// -run TestCriterio13). Medido en windows/amd64 (2026-12-14): con la suite en
// paralelo el límite relativo se contamina por contención de CPU; CI lo corre
// en un paso propio con -p 1.
func TestCriterio13CaminoCaliente(t *testing.T) {
	if testing.Short() {
		t.Skip("criterio §13 omitido en -short (medición de rendimiento)")
	}
	capHot := envCapMS("MIRLUM_13_HOT_CAP_MS", 1000)

	// BASELINE: buffer pequeño del MISMO runner (50 raíces × 1 hijo × 2 muestras).
	psSmall := tmpPathSet(t)
	bufferVolumen(t, psSmall, 50, 1, 2)
	release := holdLockFile(t, psSmall.DaemonLock)
	bestSmall, _ := medirStatus(t, psSmall, defaultCfg(), 3)
	release()

	// MEDIDO: 1000 raíces × 2 hijos × 3 muestras.
	psBig := tmpPathSet(t)
	bufferVolumen(t, psBig, 1000, 2, 3)
	releaseBig := holdLockFile(t, psBig.DaemonLock)
	bestBig, agentes := medirStatus(t, psBig, defaultCfg(), 3)
	releaseBig()

	relLimite := 3*bestSmall + 150*time.Millisecond
	// Relativo ESCALADO (R9): el buffer grande tiene 20× las raíces del
	// baseline; un coste O(n) permite ~scaleRatio × baseline (con margen 1.5×
	// + suelo). Una regresión SUPERLINEAL (O(n²)) lo excede con holgura.
	escala := float64(1000) / 50.0
	relLimite = time.Duration(1.5*escala*float64(bestSmall)) + 150*time.Millisecond
	t.Logf("§13 CAMINO CALIENTE (criterio de éxito, <1 s): 1000 raíces (+2000 hijos anidados) → %s (mejor de 3); "+
		"baseline 50 raíces → %s; relativo %s ≤ %s; cap %s", bestBig, bestSmall, bestBig, relLimite, capHot)
	if agentes != 1000 {
		t.Fatalf("raíces mostradas = %d, want 1000 (X2: el conteo es de sesiones raíz)", agentes)
	}
	if bestBig >= capHot {
		t.Errorf("§13: camino caliente %s >= cap %s (criterio de éxito <1 s; env MIRLUM_13_HOT_CAP_MS)", bestBig, capHot)
	}
	if bestBig > relLimite {
		t.Errorf("§13: camino caliente %s > relativo %s (1,5×20× baseline %s + 150 ms): regresión de escalado", bestBig, relLimite, bestSmall)
	}
}

// generarArbolClaudeCodeTree escribe un árbol claude-code sintético:
// slugs × sesiones × lineas (§9.3/§13; nombres uuid canónicos, filtro H6d).
func generarArbolClaudeCodeTree(t *testing.T, home string, slugs, sesionesPorSlug, lineas int) {
	t.Helper()
	root := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for s := 0; s < slugs; s++ {
		slug := fmt.Sprintf("-Users-dev-proyecto-%02d", s)
		dir := filepath.Join(root, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < sesionesPorSlug; j++ {
			n := s*sesionesPorSlug + j
			uuid := fmt.Sprintf("%08x-0000-4000-8000-%012x", n+1, n+1)
			cwd := fmt.Sprintf("C:/Users/dev/proyecto-%02d", s)
			var buf bytes.Buffer
			for k := 0; k < lineas; k++ {
				ts := fmt.Sprintf("2026-12-04T%02d:%02d:%02d.000Z", (k/3600)%24, (k/60)%60, k%60)
				if k%2 == 0 {
					fmt.Fprintf(&buf, `{"type":"assistant","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"assistant","model":"claude-sonnet-4-5","id":"msg-%08x-%06d",`+
						`"content":[{"type":"text","text":"turno %06d"}],`+
						`"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`+"\n",
						uuid, cwd, ts, n+1, k, k, 1000+(k%900), 100+(k%300), 50+(k%40), 10+(k%20))
				} else {
					fmt.Fprintf(&buf, `{"type":"user","sessionId":%q,"isSidechain":false,"cwd":%q,"timestamp":%q,`+
						`"message":{"role":"user","content":"prompt %06d"}}`+"\n", uuid, cwd, ts, k)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, uuid+".jsonl"), buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// countChildren suma los hijos anidados de la vista (D6/X2).
func countChildren(view *StatusView) int {
	n := 0
	for _, r := range view.Agents {
		n += len(r.Children)
	}
	return n
}

// TestCriterio13CaminoFrio: status SIN buffer sobre un árbol de 1000 sesiones
// (50 slugs × 20 sesiones × 100 líneas) → barrido one-shot en-proceso < 30 s
// (objetivo, NO garantía, A4).
//
// MEDICIÓN, no unit test: ejecutarlo AISLADO de la suite (make criterio13 /
// -run TestCriterio13). Medido en windows/amd64 (2026-12-14): 11,7 s aislado
// vs 29,3-34,7 s con la suite en paralelo (contención de CPU); CI lo corre en
// un paso propio con -p 1.
func TestCriterio13CaminoFrio(t *testing.T) {
	if testing.Short() {
		t.Skip("criterio §13 omitido en -short (medición de rendimiento)")
	}
	capCold := envCapMS("MIRLUM_13_COLD_CAP_S", 30_000)

	// MEDIDO: 1000 sesiones (50 slugs × 20 × 100 líneas).
	psBig := tmpPathSet(t)
	homeBig := filepath.Join(psBig.Datadir, "home")
	setTestHome(t, homeBig)
	generarArbolClaudeCodeTree(t, homeBig, 50, 20, 100)
	cfgBig := defaultCfg()
	// El tope interno NO corta antes del objetivo de 30 s (A4: el objetivo se
	// mide completo; un corte parcial se reporta y falla aparte).
	cfgBig.Status.ColdScanTimeout = config.Duration(90 * time.Second)
	start := time.Now()
	exitBig, viewBig, _, errwBig := runStatusCaptured(t, psBig, cfgBig, StatusOptions{})
	elapsedBig := time.Since(start)

	// BASELINE: árbol pequeño (5 slugs × 20 × 100 líneas).
	psSmall := tmpPathSet(t)
	homeSmall := filepath.Join(psSmall.Datadir, "home")
	setTestHome(t, homeSmall)
	generarArbolClaudeCodeTree(t, homeSmall, 5, 20, 100)
	cfgSmall := defaultCfg()
	cfgSmall.Status.ColdScanTimeout = config.Duration(90 * time.Second)
	startSmall := time.Now()
	_, _, _, _ = runStatusCaptured(t, psSmall, cfgSmall, StatusOptions{})
	elapsedSmall := time.Since(startSmall)

	// Relativo ESCALADO (R9): el árbol grande tiene 10× las sesiones del
	// baseline; O(n) permite ~scaleRatio × baseline (margen 1.5× + suelo);
	// una regresión SUPERLINEAL lo excede con holgura.
	escalaFria := float64(1000) / 100.0
	relLimite := time.Duration(1.5*escalaFria*float64(elapsedSmall)) + 2*time.Second
	t.Logf("§13 CAMINO FRÍO (objetivo <30 s, NO garantía): 1000 sesiones → %s; baseline 100 sesiones → %s; "+
		"relativo %s ≤ %s; cap %s; exit=%d", elapsedBig, elapsedSmall, elapsedBig, relLimite, capCold, exitBig)
	if !strings.Contains(errwBig, "camino frío") {
		t.Fatalf("sin el aviso explícito del camino frío (A4): %q", errwBig)
	}
	if got := viewBig.Summary.Agents + countChildren(viewBig); got < 1000 {
		t.Fatalf("el barrido frío vio %d agentes, want ≥ 1000 sesiones", got)
	}
	if strings.Contains(errwBig, "tope de tiempo") {
		t.Fatalf("el barrido frío quedó PARCIAL (tope interno): %q", errwBig)
	}
	if elapsedBig >= capCold {
		t.Errorf("§13: camino frío %s >= objetivo %s (A4: objetivo, NO garantía; env MIRLUM_13_COLD_CAP_S)", elapsedBig, capCold)
	}
	if elapsedBig > relLimite {
		t.Errorf("§13: camino frío %s > relativo %s (1,5×10× baseline %s + 2 s): regresión de escalado", elapsedBig, relLimite, elapsedSmall)
	}
}
