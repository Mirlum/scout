// Package resbudget measures RSS and CPU itself (Windows: GetProcessMemoryInfo
// via gopsutil; macOS: ru_maxrss; Linux: VmHWM) for TestResourceBudget (§9.4):
// assertions with RELATIVE margins against the baseline of the same runner +
// hard absolute caps that are configurable (R9). The budget is measured on the
// REAL scout binary as a subprocess (ChildSampler): the budget belongs to the
// daemon, not to the test binary that invokes it.
package resbudget
