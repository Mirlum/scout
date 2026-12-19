// Package aggregate maintains the local aggregator's counters (§6):
// conversion of per-session CUMULATIVE values to period DELTAS (§6.1, the
// rule that feeds samples_rollup — identical to the compaction backfill),
// state-contract budget thresholds (§1.5, WARNING/CRITICAL for consumption
// above the per-window threshold; they ONLY raise the state), sync_outbox
// kinds and policy (§5/S6a: truncation to 8 KB with a marker in store), and
// the parser dedup-state cap policy (H1: FIFO consolidation — see
// dedup_state.go for the complete decision and trade-offs). Each evaluation
// produces one persisted sample; event-driven pacing with a slow tick
// (reconciliation, default 60 s). Implemented in step 4 (§12, M1.4). It NEVER
// stores content (the step 3 boundary).
package aggregate
