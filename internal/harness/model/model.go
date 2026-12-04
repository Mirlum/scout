package model

// Estados del contrato de estados del agente (§1.5). UNKNOWN es honestidad, no
// error: nunca se degrada a OK por silencio y viaja siempre con su motivo.
type Estado string

const (
	EstadoOK       Estado = "OK"       // fuente crece, o procesos vivos en reposo legítimo (corroboración por harness)
	EstadoWarning  Estado = "WARNING"  // inactividad prolongada con procesos vivos, o consumo sobre umbral
	EstadoCritical Estado = "CRITICAL" // harness sin procesos con turno en curso (por-harness garantizado), o presupuesto agotado
	EstadoUnknown  Estado = "UNKNOWN"  // schema_unverified | schema_drift | source_unreadable | daemon_not_running | stale
)

// Confidence acompaña a cada muestra (§1.5, ajuste v1.1 #2).
type Confidence string

const (
	ConfidenceMeasured  Confidence = "measured"  // valores leídos directamente de la fuente
	ConfidenceEstimated Confidence = "estimated" // derivados (tokens reconstruidos, costo estimado, liveness por reconciliación)
)

// TODO(M1.1, §12 paso 1): modelo común tipado completo — muestra con
// estado+motivo+confidence, attrs allowlist-only (≤ 8 KB), fuente/cursor, y el
// modelo que consumen store y CLI.
