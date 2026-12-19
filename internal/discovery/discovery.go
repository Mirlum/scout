package discovery

import "github.com/shirou/gopsutil/v4/process"

// TODO(M1.3): discovery — unit unassigned in the construction plan §12;
// assign a step before implementing.
// Harness detection — primary signal = FS activity
// of the source (growing transcript, D4); corroboration = live harness process
// via gopsutil (executable name / command line; patterns
// [TO VERIFY] against a real installation, §2.1). Process↔session association
// ONLY on a best-effort basis via cwd (A2, R12). An unresolvable root →
// harness.not_installed.

// Sampler is the stub of the process sampler (corroboration, D3).
type Sampler struct{}

// gopsutilWiring keeps the design dependency (§8.2, D3) pinned in go.mod
// until the implementation arrives; it is not business logic.
var _ = process.Processes
