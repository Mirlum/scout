package resbudget

// TODO(M1.6, §12 paso 6): medición y líneas base de §9.4 —
//  1. `watch --once` sobre árbol sintético grande → RSS pico ≤ base × margen
//     (default 1.25, en config), duración < 60 s.
//  2. Residente con tormenta de eventos 120 s → RSS ≤ 1.25 × base; CPU ≤ base + margen.
//  3. Reposo 60 s → CPU casi nula (≤ base + margen) y sin fuga (delta RSS < 5 MB).
// Topes duros como red de seguridad, en config (no hardcoded): RSS < 50 MB,
// CPU < 1 % reposo, < 2 % tormenta (§1.1.5, R9). El test falla si se excede.

// Budget es el stub del medidor de presupuesto de recursos.
type Budget struct{}
