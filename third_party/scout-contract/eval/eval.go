// Package eval contains the pure state rules shared by the node and the
// central: liveness and sample freshness, outbox watermark and item
// disposition, task expiry and configuration drift.
//
// Every function is pure: the clock, thresholds and inputs are injected, there
// is no I/O and time.Now is never called. The same fixture therefore yields
// the same result on both sides.
package eval

import (
	"sort"

	"github.com/mirlum/scout-contract/contract"
)

// Thresholds are the liveness and freshness windows. Zero fields fall back to
// the contract defaults in DefaultThresholds; callers normally pass explicit
// values so the fixture is self-contained.
type Thresholds struct {
	HeartbeatIntervalMS int64 `json:"heartbeat_interval_ms"`
	UnreachableAfterMS  int64 `json:"unreachable_after_ms"`
	StaleAfterMS        int64 `json:"stale_after_ms"`
}

// DefaultThresholds returns the wire v1 defaults: 30 s heartbeat, 105 s
// unreachable window (3 * interval + 15 s grace) and 15 min freshness.
func DefaultThresholds() Thresholds {
	return Thresholds{
		HeartbeatIntervalMS: contract.HeartbeatIntervalMS,
		UnreachableAfterMS:  contract.UnreachableAfterMS,
		StaleAfterMS:        contract.StaleAfterMS,
	}
}

// Administrative statuses of a node or instance.
const (
	AdminActive     = "active"
	AdminRevoked    = "revoked"
	AdminLeft       = "left"
	AdminSuperseded = "superseded"
)

// Derived node states.
const (
	StateUnreachable    = "unreachable"
	StateNoFreshSamples = "no_fresh_samples"
	StateHealthy        = "healthy"
	StateRevoked        = "revoked"
	StateLeft           = "left"
	StateSuperseded     = "superseded"
)

// Reasons emitted by Liveness.
const (
	ReasonOK               = "ok"
	ReasonAdminStatus      = "admin_status"
	ReasonNoHeartbeat      = "no_heartbeat"
	ReasonHeartbeatExpired = "heartbeat_expired"
	ReasonNoSamplesYet     = "no_samples_yet"
	ReasonStaleSamples     = "stale_samples"
)

// LivenessInput is what the central knows about a node/instance at nowMS.
// Both timestamps MUST be central reception times, recorded with the central's
// clock when the valid heartbeat and the newest sample arrived; never the
// node's own timestamps (heartbeat timestamp or sample ts), which are subject
// to clock skew. As a defensive rule, a timestamp in the future (negative age)
// is treated as age 0, i.e. fresh, and never extends liveness beyond the
// moment it is actually observed.
type LivenessInput struct {
	AdminStatus       string `json:"admin_status,omitempty"`
	LastHeartbeatAtMS *int64 `json:"last_heartbeat_at_ms"`
	LastSampleAtMS    *int64 `json:"last_sample_at_ms"`
}

// LivenessResult is the derived state and its mandatory reason.
type LivenessResult struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// Liveness derives the observable node state from heartbeats and samples.
// Administrative statuses (revoked, left, superseded) take precedence over
// the computed liveness and are reported as their own states.
func Liveness(in LivenessInput, nowMS int64, th Thresholds) LivenessResult {
	if th.UnreachableAfterMS <= 0 || th.StaleAfterMS <= 0 {
		def := DefaultThresholds()
		if th.UnreachableAfterMS <= 0 {
			th.UnreachableAfterMS = def.UnreachableAfterMS
		}
		if th.StaleAfterMS <= 0 {
			th.StaleAfterMS = def.StaleAfterMS
		}
	}
	switch in.AdminStatus {
	case "", AdminActive:
		// computed below
	case AdminRevoked, AdminLeft, AdminSuperseded:
		return LivenessResult{State: in.AdminStatus, Reason: ReasonAdminStatus}
	default:
		return LivenessResult{State: StateUnreachable, Reason: ReasonAdminStatus}
	}
	if in.LastHeartbeatAtMS == nil {
		return LivenessResult{State: StateUnreachable, Reason: ReasonNoHeartbeat}
	}
	if ageMS(nowMS, *in.LastHeartbeatAtMS) > th.UnreachableAfterMS {
		return LivenessResult{State: StateUnreachable, Reason: ReasonHeartbeatExpired}
	}
	if in.LastSampleAtMS == nil {
		return LivenessResult{State: StateNoFreshSamples, Reason: ReasonNoSamplesYet}
	}
	if ageMS(nowMS, *in.LastSampleAtMS) > th.StaleAfterMS {
		return LivenessResult{State: StateNoFreshSamples, Reason: ReasonStaleSamples}
	}
	return LivenessResult{State: StateHealthy, Reason: ReasonOK}
}

// ageMS returns the non-negative age of pastMS at nowMS. A timestamp in the
// future is normalised to age 0 rather than producing a negative age that
// would silently look fresh for an unbounded period.
func ageMS(nowMS, pastMS int64) int64 {
	if pastMS > nowMS {
		return 0
	}
	return nowMS - pastMS
}

// Watermark returns the highest outbox id such that every id in
// (start, result] is resolved, either because it has a terminal result
// (terminalIDs) or because it lies inside a locally discarded range. It is
// the contiguous frontier used to prune confirmed outbox rows; a gap that is
// neither confirmed nor declared discarded stops the frontier.
func Watermark(start uint64, terminalIDs []uint64, discarded []contract.DiscardedRange) uint64 {
	if start == ^uint64(0) {
		return start
	}
	type interval struct{ from, to uint64 }
	ivs := make([]interval, 0, len(terminalIDs)+len(discarded))
	floor := start + 1
	for _, id := range terminalIDs {
		if id > start {
			ivs = append(ivs, interval{id, id})
		}
	}
	for _, r := range discarded {
		if r.From == 0 || r.To < r.From || r.To <= start {
			continue
		}
		from := r.From
		if from < floor {
			from = floor
		}
		ivs = append(ivs, interval{from, r.To})
	}
	if len(ivs) == 0 {
		return start
	}
	sort.Slice(ivs, func(i, j int) bool {
		if ivs[i].from != ivs[j].from {
			return ivs[i].from < ivs[j].from
		}
		return ivs[i].to < ivs[j].to
	})
	resolvedTo := start
	for _, iv := range ivs {
		// The next interval must overlap the resolved frontier or start
		// exactly at the next id (from <= resolvedTo+1). The difference form
		// avoids overflowing resolvedTo+1 when resolvedTo is MaxUint64.
		if iv.from > resolvedTo && iv.from-resolvedTo > 1 {
			break
		}
		if iv.to > resolvedTo {
			resolvedTo = iv.to
		}
		if resolvedTo == ^uint64(0) {
			break
		}
	}
	return resolvedTo
}

// ItemDisposition is the effect of one outbox item result on the node's
// local row. Terminal items may be pruned (accepted/duplicate are confirmed,
// non-retryable rejection is permanent); Retry items stay pending and are
// resent with the same outbox_id.
type ItemDisposition struct {
	Terminal  bool `json:"terminal"`
	Confirmed bool `json:"confirmed"`
	Retry     bool `json:"retry"`
	Permanent bool `json:"permanent"`
}

// ItemDispositionFor classifies an outbox item result. ok is false for an
// unknown status, which receivers must treat as a contract violation.
func ItemDispositionFor(status string, retryable bool) (d ItemDisposition, ok bool) {
	switch status {
	case contract.ItemStatusAccepted, contract.ItemStatusDuplicate:
		return ItemDisposition{Terminal: true, Confirmed: true}, true
	case contract.ItemStatusRejected:
		if retryable {
			return ItemDisposition{Retry: true}, true
		}
		return ItemDisposition{Terminal: true, Permanent: true}, true
	default:
		return ItemDisposition{}, false
	}
}

// TaskExpired reports whether a task is no longer valid at nowMS. A task is
// expired once nowMS reaches expires_at_ms; expired tasks are rejected
// without effect.
func TaskExpired(task contract.Task, nowMS int64) bool {
	return nowMS >= task.ExpiresAtMS
}

// Drift states for the applied configuration revision reported in heartbeats.
const (
	DriftInSync = "in_sync"
	DriftBehind = "behind" // the node has not applied the desired revision yet
	DriftAhead  = "ahead"  // the node reports a revision newer than the desired one
)

// DriftResult is the comparison of the desired and applied config revisions.
type DriftResult struct {
	State string `json:"state"`
}

// Drift compares the desired revision held by the central with the applied
// revision reported by the node heartbeat.
func Drift(desiredRevision, appliedRevision uint64) DriftResult {
	switch {
	case appliedRevision < desiredRevision:
		return DriftResult{State: DriftBehind}
	case appliedRevision > desiredRevision:
		return DriftResult{State: DriftAhead}
	default:
		return DriftResult{State: DriftInSync}
	}
}
