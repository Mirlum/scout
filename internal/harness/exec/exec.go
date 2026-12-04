package exec

import "context"

// TODO(post-hito, §3.2/§10.3): capa ejecutable FUERA del hito 1 — habitat
// previsto: WASM con wazero (puro-Go, mantiene CGO_ENABLED=0) o subproceso con
// contrato JSONL por stdio (timeout, kill, sin red, firma verificada). El
// manifiesto ya reserva el campo (`exec: null` hoy).

// MetricEvent es el stub del evento de métricas del modelo común (§6); se
// reemplaza por el tipo real del paquete model cuando exista (M1.1, §12 paso 1).
type MetricEvent struct{}

// SourceConfig es el stub de la configuración de fuente declarada en el
// manifiesto (§3.1).
type SourceConfig struct{}

// ExecutableAdapter es la interface de la capa ejecutable (§3.2), reservada
// sin implementaciones en hito 1.
type ExecutableAdapter interface {
	// Open arranca la fuente y devuelve un stream de eventos ya en el modelo
	// común. El manifiesto declara el habitat: wasm | subprocess.
	Open(ctx context.Context, cfg SourceConfig) (EventStream, error)
}

// EventStream es el stream de eventos de un adapter ejecutable (§3.2).
type EventStream interface {
	Events() <-chan MetricEvent // solo métricas redactadas; contratos de §6
	Err() <-chan error
	Close() error
}
