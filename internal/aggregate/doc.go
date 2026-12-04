// Package aggregate mantiene los contadores del agregador local (§6):
// conversión de ACUMULADOS por sesión a DELTAS del periodo (§6.1, la regla
// que alimenta samples_rollup — idéntica al backfill de compactación),
// umbrales de presupuesto del contrato de estados (§1.5, WARNING/CRITICAL
// por consumo sobre umbral por ventana, SOLO elevan), kinds y política del
// sync_outbox (§5/S6a: truncado a 8 KB con marcador en store) y la política
// de cap del estado de dedup de los parsers (H1: consolidación FIFO — ver
// dedup_state.go para la decisión completa y sus trade-offs). Cada
// evaluación produce una muestra persistida; ritmo dirigido por eventos con
// tick lento (reconciliación, default 60 s). Implementado en el paso 4
// (§12, M1.4). NUNCA guarda contenido (frontera del paso 3).
package aggregate
