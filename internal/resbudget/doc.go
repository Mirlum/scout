// Package resbudget auto-mide RSS y CPU (Windows: GetProcessMemoryInfo vía
// gopsutil; macOS: ru_maxrss; Linux: VmHWM) para el TestResourceBudget (§9.4):
// aserciones con márgenes RELATIVOS contra línea base del mismo runner + topes
// duros absolutos configurables (R9). El presupuesto se mide sobre el BINARIO
// REAL de agentwatch como subproceso (ChildSampler): el budget es del daemon,
// no del binario de test que lo invoca.
package resbudget
