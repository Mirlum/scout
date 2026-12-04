package discovery

import "github.com/shirou/gopsutil/v4/process"

// TODO(M1.3): discovery — unidad no asignada en el plan de construcción §12;
// asignar paso antes de implementar.
// Detección por harness — señal primaria = actividad FS
// de la fuente (transcript que crece, D4); corroboración = proceso vivo del
// harness vía gopsutil (nombre de ejecutable / línea de comando; patrones
// [A VERIFICAR] contra instalación real, §2.1). Asociación proceso↔sesión SOLO
// best-effort vía cwd (A2, R12). Un root no resoluble → harness.not_installed.

// Sampler es el stub del muestreador de procesos (corroboración, D3).
type Sampler struct{}

// gopsutilWiring mantiene la dependencia del diseño (§8.2, D3) fija en go.mod
// mientras llega la implementación; no es lógica de negocio.
var _ = process.Processes
