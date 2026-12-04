// Package resbudget auto-mide RSS y CPU del propio proceso (Windows:
// GetProcessMemoryInfo vía gopsutil; macOS: ru_maxrss; Linux: VmHWM) para el
// TestResourceBudget (§9.4): aserciones con márgenes RELATIVOS contra línea
// base del mismo runner + topes duros absolutos configurables (R9).
package resbudget
