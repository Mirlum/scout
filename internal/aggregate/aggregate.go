// Package aggregate implements the local aggregator (§6, §12 step 4):
//
//   - Conversion of CUMULATIVE values to DELTAS: parsers emit samples with
//     per-session cumulative totals (opencode: aggregate session_v2 columns,
//     R14; claude-code: the H1 dedup state's sumUsage). The hourly rollup
//     (§5 samples_rollup) needs PERIOD consumption:
//     delta(sample) = cum(sample) − cum(last persisted sample for the agent)
//     — the SAME rule that the compaction backfill applies to raw data
//     (store.Compact), so both paths produce the same series. A negative delta
//     (state reset: transcript rewritten under the cursor) is clamped to 0:
//     those tokens were already counted in the previous series and must not
//     be summed again.
//   - State-contract budget thresholds (§1.5): WARNING for consumption above
//     the per-window threshold and CRITICAL for exhausted budget, evaluated
//     over PER-WINDOW consumption: deltas from samples_rollup inside the
//     window + the delta of the current sample (the session cumulative NEVER
//     enters — it would inflate the window with the entire history).
//   - sync_outbox kinds and truncation (§5, S6a — the truncation itself lives
//     in store.TruncatePayload).
//   - Parser dedup-state cap policy (H1), with the full rationale in
//     dedup_state.go: FIFO consolidation of the oldest usage entries — the
//     session cumulative totals live in the samples, so consolidation does
//     NOT lose metrics.
//
// It NEVER stores content (the step 3 boundary is already established): the
// aggregator only sees redacted samples from the common model.
package aggregate

import (
	"encoding/json"
	"fmt"

	"github.com/mirlum/scout/internal/harness/model"
)

// Cumulative is the per-session cumulative value relevant to the rollup (§5):
// input/output tokens and cost when the source provides it (D4: cost 0.0 is
// valid data).
type Cumulative struct {
	In, Out int64
	Cost    float64
	HasCost bool
}

// numOfAny extracts a number from an attrs value: attrs TRAVEL through JSON
// (samples.attrs → float64 when read back, §5) but are int64 in the parser's
// memory — both forms must produce the SAME cumulative value (the delta
// baseline is identical regardless of its origin).
func numOfAny(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int64:
		return float64(t), true
	case int:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	}
	return 0, false
}

// CumulativeOf extracts a sample's cumulative value: attrs breakdown
// (tokens_input/tokens_output/cost_usd) and, without a breakdown, the sample
// total (§5 rollup: "breakdown if the source provides it (attrs); otherwise,
// total in tokens_in").
func CumulativeOf(s model.Sample) Cumulative {
	c := Cumulative{}
	if v, ok := numOfAny(s.Attrs["tokens_input"]); ok {
		c.In = int64(v)
	}
	if v, ok := numOfAny(s.Attrs["tokens_output"]); ok {
		c.Out = int64(v)
	}
	if v, ok := numOfAny(s.Attrs["cost_usd"]); ok {
		c.Cost = v
		c.HasCost = true
	}
	if c.In == 0 && c.Out == 0 && s.Tokens != nil {
		c.In = *s.Tokens
	}
	return c
}

// Delta is a sample's contribution to the hourly rollup (§5).
type Delta struct {
	AgentID     string
	BucketStart int64 // epoch ms aligned to one hour
	TokensIn    int64
	TokensOut   int64
	Cost        float64
	HasCost     bool
	Estado      model.Estado
}

// HourBucket aligns an epoch ms value to the start of its hour (§5
// bucket_start).
func HourBucket(ts int64) int64 { return ts - ts%3_600_000 }

// diff returns a sample's delta against the agent's previous baseline (§6.1
// rule: "tokens reconstructed by the difference of cumulative values";
// negative → 0).
func diff(prev, now Cumulative) (in, out int64, cost float64, hasCost bool) {
	in = max0(now.In - prev.In)
	out = max0(now.Out - prev.Out)
	if now.HasCost {
		cost = maxF(now.Cost - prev.Cost)
		hasCost = true
	}
	return in, out, cost, hasCost
}

func max0(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func maxF(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

// DeltaOf calculates ONE sample's delta against prev (which is NOT mutated)
// and returns the new cumulative value so the caller can store it as the
// baseline.
func DeltaOf(prev Cumulative, s model.Sample) Delta {
	now := CumulativeOf(s)
	in, out, cost, hasCost := diff(prev, now)
	return Delta{
		AgentID:     s.AgentID,
		BucketStart: HourBucket(s.Ts),
		TokensIn:    in,
		TokensOut:   out,
		Cost:        cost,
		HasCost:     hasCost,
		Estado:      s.Estado,
	}
}

// OutboxKind decides the sync_outbox kind for a sample (§5: 'sample' |
// 'state_change' | 'drift' | 'warning' | 'critical'). In milestone 1 the
// outbox receives every pushable item: one sample per row; the kind reflects
// the state (UNKNOWN samples with a schema reason are 'drift';
// daemon_not_running and stale are evaluated ON READ (C1) and are never
// persisted here).
func OutboxKind(s model.Sample) string {
	switch {
	case s.Estado == model.EstadoCritical:
		return "critical"
	case s.Estado == model.EstadoWarning:
		return "warning"
	case s.Estado == model.EstadoUnknown:
		switch model.StatusReason(s.Reason) {
		case model.ReasonSchemaDrift, model.ReasonSchemaUnverified:
			return "drift"
		}
		return "sample"
	default:
		return "sample"
	}
}

// Budget contains the state-contract budget thresholds (§1.5,
// config.toml [thresholds]). 0 = disabled.
type Budget struct {
	WindowMS       int64
	WarningTokens  int64
	CriticalTokens int64
	WarningCost    float64
	CriticalCost   float64
}

// BudgetEval evaluates the budget thresholds over WINDOW consumption
// (tokens = in+out from samples_rollup INSIDE the window + the delta of the
// current sample, which has not been persisted yet; cost likewise — the
// caller passes them already summed). The session CUMULATIVE value NEVER
// enters here: it would inflate the window with the entire history of a long
// session and trigger the §1.5 thresholds without real per-window
// consumption. It ONLY RAISES the state: UNKNOWN is not degraded and a
// CRITICAL caused by an agent failure (E1, its own reason) is not lowered
// because of budget; it returns ok=false when consumption does not exceed a
// threshold. The state is returned as model.EstadoConMotivo: a WARNING/CRITICAL
// without a reason is impossible to construct (§1.5).
func BudgetEval(windowTokens int64, windowCost float64, b Budget) (model.EstadoConMotivo, bool) {
	if b.WindowMS <= 0 {
		return model.EstadoConMotivo{}, false
	}
	if b.CriticalTokens > 0 && windowTokens >= b.CriticalTokens {
		return model.CriticalMotivado("budget_exhausted"), true
	}
	if b.WarningTokens > 0 && windowTokens >= b.WarningTokens {
		return model.WarningMotivado("budget_warning"), true
	}
	if b.CriticalCost > 0 && windowCost >= b.CriticalCost {
		return model.CriticalMotivado("budget_exhausted"), true
	}
	if b.WarningCost > 0 && windowCost >= b.WarningCost {
		return model.WarningMotivado("budget_warning"), true
	}
	return model.EstadoConMotivo{}, false
}

// attrsJSON serializes a sample's attrs for samples.attrs/sync_outbox.
func attrsJSON(s model.Sample) (string, error) {
	if len(s.Attrs) == 0 {
		return "", nil
	}
	b, err := json.Marshal(s.Attrs)
	if err != nil {
		return "", fmt.Errorf("aggregate: attrs are not JSON-serializable: %w", err)
	}
	return string(b), nil
}
