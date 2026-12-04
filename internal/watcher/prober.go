// Corroboración de procesos con gopsutil (D3, A2): muestreo lento del árbol
// de procesos local a nivel de HARNESS ("¿hay algún proceso de este harness
// vivo?" — GARANTIZADO) y por SESIÓN solo best-effort, SOLO cuando el cwd del
// proceso permite enlazarla (R12: si el cwd no está disponible — permisos/OS
// — la asociación por sesión no se emite y doctor lo reporta; un CRITICAL por
// sesión jamás se emite sin enlace verificado). Muestreo de procesos incluye
// la app de escritorio de opencode (D3: OpenCode.exe).
//
// Los cwds leídos viven SOLO en memoria del daemon (jamás persistidos en
// claro: una ruta de proyecto va siempre por redact/hash, §6.2).

package watcher

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// HarnessProcs es el resultado de corroborar UN harness.
type HarnessProcs struct {
	Harness string
	Procs   int      // procesos vivos del harness (nivel HARNESS: garantizado, A2)
	WithCWD int      // procesos con cwd legible (best-effort)
	CWDs    []string // cwds legibles (en memoria; el daemon enlaza por sesión, A2/R12)
}

// Live informa si hay algún proceso vivo del harness (nivel HARNESS).
func (h HarnessProcs) Live() bool { return h.Procs > 0 }

// SessionCWDAvailable informa si la asociación proceso↔sesión está
// disponible en este OS/muestreo (doctor lo reporta, A2: si no está
// disponible, el CRITICAL por sesión degrada a corroboración por harness).
func (h HarnessProcs) SessionCWDAvailable() bool { return h.WithCWD > 0 }

// procPatterns son los patrones de corroboración por harness (§2.1/§2.2/§2.3;
// tolerantes a versión — R15). Substring sobre el nombre de ejecutable y la
// línea de comando, en minúsculas:
//   - claude-code: `claude`, `claude.exe`, node …/claude [A VERIFICAR]
//   - opencode: opencode-cli.exe / OpenCode.exe / opencode-pty.exe (R15, D3)
//   - hermes: proceso `hermes` (python; incluye `hermes acp`)
var procPatterns = map[string][]string{
	"claude-code": {"claude"},
	"opencode":    {"opencode-cli", "opencode-pty", "opencode"},
	"hermes":      {"hermes"},
}

// ProbeProcesses hace UN muestreo del árbol de procesos y devuelve la
// corroboración por harness (solo los harnesses pedidos). El intervalo del
// muestreo lo maneja el daemon (default 15 s, D3).
func ProbeProcesses(ctx context.Context, harnesses []string) (map[string]HarnessProcs, error) {
	wanted := map[string]HarnessProcs{}
	for _, h := range harnesses {
		wanted[h] = HarnessProcs{Harness: h}
	}
	procs, err := gopsprocess.ProcessesWithContext(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range procs {
		name := ""
		if n, err := p.Name(); err == nil {
			name = strings.ToLower(n)
		}
		cmdline := ""
		if cl, err := p.Cmdline(); err == nil {
			cmdline = strings.ToLower(cl)
		}
		hits := make([]string, 0, 1)
		for harness, pats := range procPatterns {
			if _, ok := wanted[harness]; !ok {
				continue
			}
			for _, pat := range pats {
				if strings.Contains(name, pat) || strings.Contains(cmdline, pat) {
					hits = append(hits, harness)
					break
				}
			}
		}
		if len(hits) == 0 {
			continue
		}
		// Desktop app incluida en el muestreo (D3): name matchea OpenCode.exe.
		for _, harness := range hits {
			h := wanted[harness]
			h.Procs++
			// A2/R12: cwd por proceso SOLO best-effort — puede no estar
			// disponible (permisos/OS); su disponibilidad se reporta.
			if cwd, err := p.Cwd(); err == nil && strings.TrimSpace(cwd) != "" {
				h.WithCWD++
				h.CWDs = append(h.CWDs, filepath.ToSlash(cwd))
			}
			wanted[harness] = h
		}
	}
	return wanted, nil
}

// ProbeIntervalMs es la granularidad mínima del muestreo (D3: default 15 s).
var ProbeIntervalMs = (15 * time.Second).Milliseconds()
