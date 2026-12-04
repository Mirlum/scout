// Package manifest carga y valida los manifiestos declarativos de harnesses
// (§3.1): embebidos vía go:embed + overrides en ~/.config/agentwatch/manifests.d
// (ADR-0007). Un manifiesto inválido deshabilita solo ese harness.
package manifest
