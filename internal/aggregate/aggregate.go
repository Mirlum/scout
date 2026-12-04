package aggregate

// TODO(M1.4, §12 paso 4): contadores por ventana → cada evaluación produce una
// muestra persistida (modelo, tokens, estado + motivo, confidence, §6.1);
// umbrales WARNING/CRITICAL del contrato §1.5 (incluye presupuesto agotado);
// CRITICAL a dos niveles por-harness (garantizado) / por-sesión (best-effort
// solo con cwd verificado, A2/R12). Estados re-evaluados en LECTURA (C1):
// stale y daemon_not_running se calculan en status/doctor, no aquí.

// Aggregator es el stub del agregador de muestras.
type Aggregator struct{}
