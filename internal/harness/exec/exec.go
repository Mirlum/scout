package exec

import "context"

// TODO(post-milestone, §3.2/§10.3): executable layer OUTSIDE milestone 1 —
// intended habitat: WASM with wazero (pure Go, keeps CGO_ENABLED=0) or a
// subprocess with a JSONL contract over stdio (timeout, kill, no network,
// verified signature). The manifest already reserves the field (`exec: null`
// today).

// MetricEvent is the stub of the metric event from the common model (§6); it
// will be replaced by the real type from the model package when it exists
// (M1.1, §12 step 1).
type MetricEvent struct{}

// SourceConfig is the stub of the source configuration declared in the
// manifest (§3.1).
type SourceConfig struct{}

// ExecutableAdapter is the interface of the executable layer (§3.2), reserved
// without implementations in milestone 1.
type ExecutableAdapter interface {
	// Open starts the source and returns a stream of events already in the
	// common model. The manifest declares the habitat: wasm | subprocess.
	Open(ctx context.Context, cfg SourceConfig) (EventStream, error)
}

// EventStream is the event stream of an executable adapter (§3.2).
type EventStream interface {
	Events() <-chan MetricEvent // only redacted metrics; §6 contracts
	Err() <-chan error
	Close() error
}
