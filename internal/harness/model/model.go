package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Estado is a state of the agent state contract (§1.5, v1.2 with C1).
// UNKNOWN represents honesty, not an error: it never silently degrades to OK
// and always travels with its reason (§1.5 "Contract rules").
type Estado string

const (
	// EstadoOK: the source is growing (recent activity), or harness processes
	// are alive in legitimate idle state (harness corroboration, A2).
	EstadoOK Estado = "OK"
	// EstadoWarning: the source has not grown for an extended period WHILE
	// harness processes are alive (possible stuck turn), or consumption exceeds
	// the threshold (tokens/cost per window above the configured limit).
	EstadoWarning Estado = "WARNING"
	// EstadoCritical: two levels (v1.2, A2) — per-harness (guaranteed): no
	// live harness process with recent turn activity; per-session
	// (best-effort, conditioned on cwd and only with a verified link and
	// confidence: measured); or exhausted budget (limit consumed).
	EstadoCritical Estado = "CRITICAL"
	// EstadoUnknown: the observed shape does not match any validated fixture
	// (schema_unverified, A1), there is a known format break (schema_drift),
	// the source is unreadable (source_unreadable), the daemon is down
	// (daemon_not_running), or the latest sample is old (stale) — the last
	// two are evaluated ON READ (C1).
	EstadoUnknown Estado = "UNKNOWN"
)

// States in canonical order (for docs/doctor); the actual severity is in
// Severity() and MaxState().
func Estados() []Estado {
	return []Estado{EstadoOK, EstadoWarning, EstadoCritical, EstadoUnknown}
}

// Valid reports whether e is one of the four contract states (§1.5).
func (e Estado) Valid() bool {
	switch e {
	case EstadoOK, EstadoWarning, EstadoCritical, EstadoUnknown:
		return true
	}
	return false
}

// Severity returns the state severity for the rollup's max_estado
// (§5, samples_rollup.max_estado): OK < WARNING < CRITICAL; UNKNOWN is counted
// separately (returns -1: it does not compete on the severity scale).
func (e Estado) Severity() int {
	switch e {
	case EstadoOK:
		return 0
	case EstadoWarning:
		return 1
	case EstadoCritical:
		return 2
	default:
		return -1 // UNKNOWN and any invalid value: counted separately
	}
}

// IsUnknown reports whether the state is UNKNOWN.
func (e Estado) IsUnknown() bool { return e == EstadoUnknown }

// MaxState calculates the maximum severity of a set of states according to
// the hourly rollup contract (§5): OK < WARNING < CRITICAL, with UNKNOWN
// counted SEPARATELY (UNKNOWN states neither degrade nor raise the bucket's
// maximum). If the set is empty or contains only UNKNOWN, the result is OK
// (minimum severity): how to present a bucket that is 100% UNKNOWN is a
// presentation decision (status/doctor), not an aggregation decision.
func MaxState(states []Estado) Estado {
	worst := EstadoOK
	for _, e := range states {
		if e == EstadoUnknown {
			continue
		}
		if e.Severity() > worst.Severity() {
			worst = e
		}
	}
	return worst
}

// Confidence accompanies every sample (§1.5, v1.1 adjustment #2).
type Confidence string

const (
	// ConfidenceMeasured: values read directly from the source.
	ConfidenceMeasured Confidence = "measured"
	// ConfidenceEstimated: derived values (tokens reconstructed from the
	// difference between cumulative values, cost estimated from pricing,
	// liveness inferred through reconciliation rather than an observed event).
	ConfidenceEstimated Confidence = "estimated"
)

// Confidences in canonical order.
func Confidences() []Confidence {
	return []Confidence{ConfidenceMeasured, ConfidenceEstimated}
}

// Valid reports whether c is a confidence from the contract (§1.5).
func (c Confidence) Valid() bool {
	switch c {
	case ConfidenceMeasured, ConfidenceEstimated:
		return true
	}
	return false
}

// StatusReason is the reason for a state. The five UNKNOWN reasons (§1.5)
// are typed; OK/WARNING/CRITICAL states carry free-form reasons that are
// ALWAYS non-empty ("a state without a reason is not a valid sample", §1.5).
type StatusReason string

const (
	// ReasonSchemaUnverified (A1): the observed shape does not match any
	// validated fixture (decision based on the observed schema hash).
	// v1.17: NO LONGER emitted as a sample state — the mechanical verification
	// (critical columns present + clean read) gates the state, and the
	// certification gap travels as AUDIT information (SchemaKnown +
	// schema_observations + doctor). KEPT because samples persisted by older
	// scouts still carry it (the table translates it; --json keeps it).
	ReasonSchemaUnverified StatusReason = "schema_unverified"
	// ReasonSchemaDrift: known format break — unknown hash with the rate of
	// unrecognized lines above the threshold (§9.5).
	ReasonSchemaDrift StatusReason = "schema_drift"
	// ReasonSourceUnreadable: the source is unreadable (permissions, corrupt or
	// locked database, truncated file, inaccessible -wal/-shm files — D2).
	ReasonSourceUnreadable StatusReason = "source_unreadable"
	// ReasonDaemonNotRunning (C1): the daemon lock is orphaned or the PID is
	// dead — evaluated ON READ (status/doctor), never persisted as a sample
	// state.
	ReasonDaemonNotRunning StatusReason = "daemon_not_running"
	// ReasonStale (C1): the latest sample exceeds stale_after (config) —
	// evaluated ON READ; the history in samples is not rewritten.
	ReasonStale StatusReason = "stale"
)

// UnknownReasons in canonical order (§1.5).
func UnknownReasons() []StatusReason {
	return []StatusReason{
		ReasonSchemaUnverified, ReasonSchemaDrift, ReasonSourceUnreadable,
		ReasonDaemonNotRunning, ReasonStale,
	}
}

// --------------------------- EstadoConMotivo

// EstadoConMotivo is the INSEPARABLE (state, reason) pair from the §1.5
// contract. It is the SANCTIONED way to produce a state: the unexported fields
// force callers through the constructors, and a non-OK state WITHOUT a reason
// is IMPOSSIBLE TO CONSTRUCT (at compile time, not at runtime):
//
//   - UNKNOWN can only come from UnknownMotivado, which REQUIRES a typed
//     StatusReason (one of the five from §1.5): omitting the argument does not
//     compile; passing "" requires an explicit cast — evasion, not omission —
//     and the constructor rejects it with a panic (a programming error, like an
//     out-of-range index).
//   - OK/WARNING/CRITICAL come from OKMotivado/WarningMotivado/
//     CriticalMotivado, which REQUIRE a reason (omission does not compile);
//     the reason is free-form (e.g. "agent_turn_failed", opencode's own E1
//     reason) but NOT empty (they panic on evasion) and can never be one of
//     the typed UNKNOWN reasons (§1.5: they express observer honesty, not a
//     diagnosis of the agent's operating condition).
//
// Sample (the flat persistence/JSON representation) retains its fields for
// database scanning; Validate REMAINS the barrier at I/O boundaries
// (database, outbox). The contract invariant is guaranteed HERE, at the point
// where the state is DECIDED.
type EstadoConMotivo struct {
	state  Estado
	reason string
}

// Estado returns the state's value.
func (p EstadoConMotivo) Estado() Estado { return p.state }

// Motivo returns the pair's reason (ALWAYS non-empty, §1.5).
func (p EstadoConMotivo) Motivo() string { return p.reason }

// freeReason validates a free-form reason (OK/WARNING/CRITICAL): non-empty
// and never one of the typed UNKNOWN reasons. Panic = explicit evasion, not
// data.
func freeReason(state Estado, reason string) string {
	if strings.TrimSpace(reason) == "" {
		panic(fmt.Sprintf("model: state %s WITHOUT a reason — a state without a reason is not a valid sample (§1.5): the constructor requires a non-empty reason", state))
	}
	if StatusReason(reason).IsUnknownReason() {
		panic(fmt.Sprintf("model: UNKNOWN reason %q in state %s — UNKNOWN reasons belong ONLY to UNKNOWN (§1.5, C1)", reason, state))
	}
	return reason
}

// OKMotivado constructs an OK state with its free-form reason (non-empty).
func OKMotivado(reason string) EstadoConMotivo {
	return EstadoConMotivo{state: EstadoOK, reason: freeReason(EstadoOK, reason)}
}

// WarningMotivado constructs a WARNING state with its free-form reason
// (non-empty).
func WarningMotivado(reason string) EstadoConMotivo {
	return EstadoConMotivo{state: EstadoWarning, reason: freeReason(EstadoWarning, reason)}
}

// CriticalMotivado constructs a CRITICAL state with its free-form reason
// (non-empty; e.g. "agent_turn_failed", opencode's own E1 reason).
func CriticalMotivado(reason string) EstadoConMotivo {
	return EstadoConMotivo{state: EstadoCritical, reason: freeReason(EstadoCritical, reason)}
}

// UnknownMotivado constructs an UNKNOWN state with one of the FIVE typed
// StatusReason values from §1.5 (omission does not compile; a cast with "" or
// a value outside the list PANICS: evasion, not omission).
func UnknownMotivado(r StatusReason) EstadoConMotivo {
	if !r.IsUnknownReason() {
		panic(fmt.Sprintf("model: invalid UNKNOWN reason %q: valid reasons are %v (§1.5)", string(r), UnknownReasons()))
	}
	return EstadoConMotivo{state: EstadoUnknown, reason: string(r)}
}

// EstadoConMotivoPersistido reconstructs the pair from PERSISTED data
// (database, outbox) — the external boundary: this process does not decide
// these values, so an invalid pair (state without a reason, UNKNOWN with a
// free-form reason, UNKNOWN reason in a regular state) returns an ERROR and
// the caller degrades honestly (C1: a state without a reason is never
// presented).
func EstadoConMotivoPersistido(state, reason string) (EstadoConMotivo, error) {
	e := Estado(state)
	if !e.Valid() {
		return EstadoConMotivo{}, fmt.Errorf("state %q outside the contract (§1.5): %v", state, Estados())
	}
	if strings.TrimSpace(reason) == "" {
		return EstadoConMotivo{}, fmt.Errorf("persisted state %s WITHOUT a reason (§1.5: a state without a reason is not a valid sample)", state)
	}
	if e == EstadoUnknown && !StatusReason(reason).IsUnknownReason() {
		return EstadoConMotivo{}, fmt.Errorf("persisted UNKNOWN with invalid reason %q: valid reasons are %v (§1.5)", reason, UnknownReasons())
	}
	if e != EstadoUnknown && StatusReason(reason).IsUnknownReason() {
		return EstadoConMotivo{}, fmt.Errorf("persisted UNKNOWN reason %q in state %s (§1.5, C1)", reason, e)
	}
	return EstadoConMotivo{state: e, reason: reason}, nil
}

// ConSecundaria composes the PRESENTATION reason (path unification, C1): a
// GLOBAL read-time reason (daemon_not_running/stale) cancels the sample's
// confidence but does NOT erase the specific persisted cause (A1) — it is
// preserved as the SECONDARY reason in "primary + secondary". It only makes
// sense for UNKNOWN (panics otherwise: a programming error); an empty
// secondary reason or one equal to the primary composes nothing.
func (p EstadoConMotivo) ConSecundaria(secondary StatusReason) EstadoConMotivo {
	if p.state != EstadoUnknown {
		panic(fmt.Sprintf("model: ConSecundaria on state %s — composition only applies to UNKNOWN (C1)", p.state))
	}
	if secondary == "" || secondary == StatusReason(p.reason) {
		return p
	}
	return EstadoConMotivo{state: p.state, reason: p.reason + " + " + string(secondary)}
}

// Aplicar is the SANCTIONED way to populate a sample's Estado/Reason from the
// typed pair (the invariant travels intact into persistence).
func (s *Sample) Aplicar(p EstadoConMotivo) {
	s.Estado, s.Reason = p.state, p.reason
}

// IsUnknownReason reports whether r is one of the five UNKNOWN reasons
// (§1.5).
func (r StatusReason) IsUnknownReason() bool {
	switch r {
	case ReasonSchemaUnverified, ReasonSchemaDrift, ReasonSourceUnreadable,
		ReasonDaemonNotRunning, ReasonStale:
		return true
	}
	return false
}

// AttrsBytesMax is the limit for a sample's attrs JSON (§5, samples.attrs,
// S6a limit): "metrics-only JSON (allowlist; ≤ 8 KB)".
const AttrsBytesMax = 8 * 1024

// Sample is a sample from the contract (§1.5, §5): the heart of milestone 1.
// It is the model produced by parse → redact → aggregate and persisted by
// store.
type Sample struct {
	// AgentID is '<harness>:<safe-source>:<native-id>' (C4: no cleartext
	// paths).
	AgentID string `json:"agent_id"`
	Ts      int64  `json:"ts"`              // epoch ms
	Model   string `json:"model,omitempty"` // model name (allowlist)
	// Tokens are the period tokens (in+out; breakdown in attrs if available).
	Tokens *int64 `json:"tokens,omitempty"`
	// Estado is 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN' (§1.5).
	Estado Estado `json:"estado"`
	// Confidence is 'measured' | 'estimated' (§1.5) — NOT NULL in samples.
	Confidence Confidence `json:"confidence"`
	// Reason is the state reason (§1.5: never empty; UNKNOWN uses
	// StatusReason).
	Reason string `json:"reason"`
	// Attrs is metrics-only JSON (≤ 8 KB): status_reason, cost_usd, tool
	// count… No content.
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Validate applies the state contract (§1.5) to the sample:
//   - valid state and confidence;
//   - a reason is ALWAYS present ("a state without a reason is not a valid
//     sample");
//   - UNKNOWN requires one of the five typed StatusReason values;
//   - UNKNOWN reasons belong ONLY to UNKNOWN (never to OK/WARNING/CRITICAL:
//     they express honesty, not a diagnosis of the operating condition);
//   - attrs within the 8 KB limit (S6a, §5).
func (s Sample) Validate() error {
	if s.AgentID == "" {
		return fmt.Errorf("sample without agent_id (C4: '<harness>:<safe-source>:<native-id>')")
	}
	if !s.Estado.Valid() {
		return fmt.Errorf("state %q outside the contract (§1.5): %v", string(s.Estado), Estados())
	}
	if !s.Confidence.Valid() {
		return fmt.Errorf("confidence %q outside the contract (§1.5): %v", string(s.Confidence), Confidences())
	}
	if strings.TrimSpace(s.Reason) == "" {
		return fmt.Errorf("a state without a reason is not a valid sample (§1.5)")
	}
	if s.Estado == EstadoUnknown && !StatusReason(s.Reason).IsUnknownReason() {
		return fmt.Errorf("invalid UNKNOWN reason %q: valid reasons are %v (§1.5)", s.Reason, UnknownReasons())
	}
	if s.Estado != EstadoUnknown && StatusReason(s.Reason).IsUnknownReason() {
		return fmt.Errorf("UNKNOWN reason %q in state %s: UNKNOWN reasons belong only to UNKNOWN (§1.5, C1)", s.Reason, s.Estado)
	}
	if len(s.Attrs) > 0 {
		if err := ValidateAttrs(s.Attrs); err != nil {
			return err
		}
	}
	return nil
}

// ValidateAttrs verifies the attrs JSON limit (≤ 8 KB, §5/S6a).
func ValidateAttrs(attrs map[string]any) error {
	b, err := json.Marshal(attrs)
	if err != nil {
		return fmt.Errorf("attrs are not JSON-serializable: %w", err)
	}
	if len(b) > AttrsBytesMax {
		return fmt.Errorf("attrs exceed %d bytes (%d): S6a limit, §5", AttrsBytesMax, len(b))
	}
	return nil
}
