package discovery

import "github.com/shirou/gopsutil/v4/process"

// TODO(M1.3, §12 paso 3): detección por harness — señal primaria = actividad FS
// de la fuente (transcript que crece, D4); corroboración = proceso vivo del
// harness vía gopsutil (nombre de ejecutable / línea de comando; patrones
// [A VERIFICAR] contra instalación real, §2.1). Asociación proceso↔sesión SOLO
// best-effort vía cwd (A2, R12). Un root no resoluble → harness.not_installed.

// Sampler es el stub del muestreador de procesos (corroboración, D3).
type Sampler struct{}

// gopsutilWiring mantiene la dependencia del diseño (§8.2, D3) fija en go.mod
// mientras llega la implementación; no es lógica de negocio.
var _ = process.Processes
