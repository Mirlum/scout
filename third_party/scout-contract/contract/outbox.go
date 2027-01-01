package contract

import (
	"bytes"
	"encoding/json"
)

// Outbox event kinds of wire version 1. Every kind carries a SamplePayload
// (possibly truncated) as its payload.
const (
	KindSample   = "sample"
	KindWarning  = "warning"
	KindCritical = "critical"
	KindDrift    = "drift"
)

// OutboxKinds lists the allowed event kinds.
var OutboxKinds = []string{KindSample, KindWarning, KindCritical, KindDrift}

// ValidOutboxKind reports whether kind is allowed.
func ValidOutboxKind(kind string) bool {
	for _, k := range OutboxKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// Sample state and confidence values carried in the outbox payload.
const (
	EstadoOK       = "OK"
	EstadoWarning  = "WARNING"
	EstadoCritical = "CRITICAL"
	EstadoUnknown  = "UNKNOWN"

	ConfidenceMeasured  = "measured"
	ConfidenceEstimated = "estimated"
)

// ValidEstado reports whether s is a contract state.
func ValidEstado(s string) bool {
	switch s {
	case EstadoOK, EstadoWarning, EstadoCritical, EstadoUnknown:
		return true
	}
	return false
}

// ValidConfidence reports whether s is a contract confidence.
func ValidConfidence(s string) bool {
	return s == ConfidenceMeasured || s == ConfidenceEstimated
}

// SamplePayload is the payload of an outbox event: the already-redacted
// Scout sample. A truncated item carries only {"__truncated__":true,"bytes":N}.
type SamplePayload struct {
	AgentID        string          `json:"agent_id,omitempty"`
	Ts             int64           `json:"ts,omitempty"`
	Model          string          `json:"model,omitempty"`
	Tokens         *int64          `json:"tokens,omitempty"`
	Estado         string          `json:"estado,omitempty"`
	Confidence     string          `json:"confidence,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	Attrs          json.RawMessage `json:"attrs,omitempty"`
	AttrsTruncated bool            `json:"attrs_truncated,omitempty"`
	Truncated      bool            `json:"__truncated__,omitempty"`
	Bytes          int             `json:"bytes,omitempty"`
}

// ValidateSamplePayload checks a sample payload. There are exactly three valid
// shapes of the payload as compact JSON:
//
//  1. a complete sample (attrs optional);
//  2. a sample without attrs plus "attrs_truncated": true (no __truncated__
//     and no bytes key);
//  3. the minimal marker {"__truncated__":true,"bytes":N}.
//
// Mixtures such as attrs_truncated together with __truncated__ are invalid.
// Unknown fields, duplicate keys at any depth and non-object values are
// rejected.
func ValidateSamplePayload(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return invalid(CodeMalformedItem, "payload", "must be a JSON object")
	}
	var p SamplePayload
	if err := DecodeStrict(raw, &p); err != nil {
		return invalid(CodeMalformedItem, "payload", "%v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return invalid(CodeMalformedItem, "payload", "is not valid JSON")
	}
	_, hasMarker := fields["__truncated__"]
	_, hasBytes := fields["bytes"]
	if p.Truncated {
		if !hasMarker {
			return invalid(CodeMalformedItem, "payload.__truncated__", "marker must be true")
		}
		if p.Bytes <= 0 {
			return invalid(CodeMalformedItem, "payload.bytes", "truncation marker requires bytes > 0")
		}
		for k := range fields {
			if k != "__truncated__" && k != "bytes" {
				return invalid(CodeMalformedItem, "payload."+k, "truncation marker carries no other fields")
			}
		}
		return nil
	}
	if hasMarker || hasBytes {
		return invalid(CodeMalformedItem, "payload", "__truncated__ and bytes are only valid in the minimal truncation marker")
	}
	if p.AgentID == "" {
		return invalid(CodeMalformedItem, "payload.agent_id", "is required")
	}
	if p.Ts <= 0 {
		return invalid(CodeMalformedItem, "payload.ts", "must be > 0")
	}
	if !ValidEstado(p.Estado) {
		return invalid(CodeMalformedItem, "payload.estado", "must be OK|WARNING|CRITICAL|UNKNOWN")
	}
	if !ValidConfidence(p.Confidence) {
		return invalid(CodeMalformedItem, "payload.confidence", "must be measured|estimated")
	}
	if p.Reason == "" {
		return invalid(CodeMalformedItem, "payload.reason", "is required")
	}
	if p.AttrsTruncated && len(bytes.TrimSpace(p.Attrs)) > 0 {
		return invalid(CodeMalformedItem, "payload.attrs", "must be omitted when attrs_truncated is true")
	}
	if len(p.Attrs) > 0 && (len(bytes.TrimSpace(p.Attrs)) == 0 || bytes.TrimSpace(p.Attrs)[0] != '{') {
		return invalid(CodeMalformedItem, "payload.attrs", "must be a JSON object when present")
	}
	return nil
}

// OutboxItem is one event in an outbox push. Payload is the compact JSON of
// the event, bounded to the effective MaxItemBytes.
type OutboxItem struct {
	OutboxID uint64          `json:"outbox_id"`
	Kind     string          `json:"kind"`
	SyncSeq  *uint64         `json:"sync_seq,omitempty"`
	Payload  json.RawMessage `json:"payload"`
}

// Validate checks the item against the hard contract limits.
func (i OutboxItem) Validate() error { return i.ValidateWithLimits(DefaultLimits()) }

// ValidateWithLimits checks the item against the effective limits.
func (i OutboxItem) ValidateWithLimits(limits Limits) error {
	if i.OutboxID == 0 {
		return invalid(CodeBadRequest, "outbox_id", "must be > 0")
	}
	if !ValidOutboxKind(i.Kind) {
		return invalid(CodeUnknownKind, "kind", "unknown outbox kind %q", i.Kind)
	}
	if i.SyncSeq != nil && *i.SyncSeq == 0 {
		return invalid(CodeBadRequest, "sync_seq", "must be > 0 when present")
	}
	if len(i.Payload) == 0 {
		return invalid(CodeMalformedItem, "payload", "is required")
	}
	if limits.MaxItemBytes > 0 && len(i.Payload) > limits.MaxItemBytes {
		return invalid(CodeItemTooLarge, "payload", "raw payload is %d bytes, limit %d", len(i.Payload), limits.MaxItemBytes)
	}
	if err := ValidateSamplePayload(i.Payload); err != nil {
		return err
	}
	return nil
}

// OutboxPushRequest is the signed body of POST /v1/nodes/{node_id}/outbox.
type OutboxPushRequest struct {
	Items []OutboxItem `json:"items"`
}

// Validate checks the batch envelope against the hard limits.
func (r OutboxPushRequest) Validate() error { return r.ValidateEnvelope(DefaultLimits()) }

// ValidateEnvelope checks only batch-level structure: a non-empty list of at
// most MaxBatchItems items with strictly increasing outbox_id values.
//
// An envelope error rejects the WHOLE batch with no effect (HTTP 400/413, no
// per-item results). Item validity is deliberately NOT checked here: an
// invalid item inside a valid envelope is a per-item non-retryable rejection
// and the rest of the batch is processed (see ValidateItemsWithLimits).
func (r OutboxPushRequest) ValidateEnvelope(limits Limits) error {
	if limits.MaxBatchItems <= 0 {
		limits = DefaultLimits()
	}
	if len(r.Items) == 0 {
		return invalid(CodeBadRequest, "items", "at least one item is required")
	}
	if len(r.Items) > limits.MaxBatchItems {
		return invalid(CodeBatchTooLarge, "items", "%d items, limit %d", len(r.Items), limits.MaxBatchItems)
	}
	var prev uint64
	for n, it := range r.Items {
		if n > 0 && it.OutboxID <= prev {
			return invalid(CodeBadRequest, "items", "outbox_id must be strictly increasing within a batch")
		}
		prev = it.OutboxID
	}
	return nil
}

// ValidateItemsWithLimits validates every item independently after the
// envelope has been accepted. The returned slice is aligned with r.Items: a
// nil entry is a valid item, a non-nil entry must be reported as a
// non-retryable rejected result for that outbox_id while the rest of the
// batch proceeds. ErrorCodeOf(err) gives the item error code.
func (r OutboxPushRequest) ValidateItemsWithLimits(limits Limits) []error {
	if limits.MaxItemBytes <= 0 || limits.MaxBatchItems <= 0 {
		def := DefaultLimits()
		if limits.MaxItemBytes <= 0 {
			limits.MaxItemBytes = def.MaxItemBytes
		}
		if limits.MaxBatchItems <= 0 {
			limits.MaxBatchItems = def.MaxBatchItems
		}
	}
	errs := make([]error, len(r.Items))
	for i, it := range r.Items {
		errs[i] = it.ValidateWithLimits(limits)
	}
	return errs
}

// Per-item result statuses of an outbox push.
const (
	ItemStatusAccepted  = "accepted"
	ItemStatusDuplicate = "duplicate"
	ItemStatusRejected  = "rejected"
)

// ItemResult is the per-item outcome of an outbox push. retryable is the
// authority for retry decisions; code is informative.
type ItemResult struct {
	OutboxID     uint64    `json:"outbox_id"`
	Status       string    `json:"status"`
	Retryable    bool      `json:"retryable"`
	Code         ErrorCode `json:"code,omitempty"`
	Message      string    `json:"message,omitempty"`
	RetryAfterMS *int64    `json:"retry_after_ms,omitempty"`
}

// Validate checks one item result.
func (r ItemResult) Validate() error {
	if r.OutboxID == 0 {
		return invalid(CodeBadRequest, "results.outbox_id", "must be > 0")
	}
	switch r.Status {
	case ItemStatusAccepted, ItemStatusDuplicate:
		if r.Retryable {
			return invalid(CodeBadRequest, "results.retryable", "must be false for %s", r.Status)
		}
		if r.Code != "" {
			return invalid(CodeBadRequest, "results.code", "must be empty for %s", r.Status)
		}
	case ItemStatusRejected:
		if r.Code == "" {
			return invalid(CodeBadRequest, "results.code", "is required for rejected items")
		}
	default:
		return invalid(CodeBadRequest, "results.status", "must be accepted|duplicate|rejected")
	}
	if err := validateMessage("results.message", r.Message); err != nil {
		return err
	}
	if r.RetryAfterMS != nil {
		if !r.Retryable {
			return invalid(CodeBadRequest, "results.retry_after_ms", "only allowed when retryable is true")
		}
		if *r.RetryAfterMS < 0 || *r.RetryAfterMS > MaxRetryAfterMS {
			return invalid(CodeBadRequest, "results.retry_after_ms", "out of range [0,%d]", MaxRetryAfterMS)
		}
	}
	return nil
}

// OutboxPushResponse is the signed body of a successful outbox push. Results
// are ordered like the request items. AckWatermark is the highest outbox_id
// such that every id received by the central up to it has a terminal result
// (accepted or permanently rejected) and none is missing without being
// declared discarded.
type OutboxPushResponse struct {
	Results      []ItemResult `json:"results"`
	AckWatermark uint64       `json:"ack_watermark"`
}

// Validate checks the response against its request items.
func (r OutboxPushResponse) Validate(req OutboxPushRequest) error {
	if len(r.Results) != len(req.Items) {
		return invalid(CodeBadRequest, "results", "must contain one result per item")
	}
	var prev uint64
	for n, res := range r.Results {
		if err := res.Validate(); err != nil {
			return err
		}
		if res.OutboxID != req.Items[n].OutboxID {
			return invalid(CodeBadRequest, "results", "results must match request items in order")
		}
		if n > 0 && res.OutboxID <= prev {
			return invalid(CodeBadRequest, "results", "outbox_id must be strictly increasing")
		}
		prev = res.OutboxID
	}
	return nil
}
