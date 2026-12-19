// Package manifest loads and validates the declarative harness manifests
// (§3.1): embedded via go:embed + overrides in ~/.config/scout/manifests.d
// (ADR-0007). An invalid manifest disables only that harness.
package manifest
