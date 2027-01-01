package contract

// Discard reasons for locally dropped outbox rows.
const (
	DiscardReasonRetention = "retention"
	DiscardReasonDiskCap   = "disk_cap"
)

// MaxDiscardedRanges bounds the discarded ranges reported in one heartbeat.
const MaxDiscardedRanges = 256

// DiscardedRange is a contiguous range of outbox ids discarded locally by the
// node without confirmation (retention or disk cap). It is reported in every
// heartbeat until the central acknowledges it.
type DiscardedRange struct {
	From          uint64 `json:"from_outbox_id"`
	To            uint64 `json:"to_outbox_id"`
	Reason        string `json:"reason"`
	DiscardedAtMS int64  `json:"discarded_at_ms"`
}

// Validate checks a discarded range.
func (r DiscardedRange) Validate() error {
	if r.From == 0 || r.To < r.From {
		return invalid(CodeBadRequest, "discarded_ranges", "invalid range [%d,%d]", r.From, r.To)
	}
	if r.Reason != DiscardReasonRetention && r.Reason != DiscardReasonDiskCap {
		return invalid(CodeBadRequest, "discarded_ranges.reason", "must be %q or %q", DiscardReasonRetention, DiscardReasonDiskCap)
	}
	if r.DiscardedAtMS <= 0 {
		return invalid(CodeBadRequest, "discarded_ranges.discarded_at_ms", "must be > 0")
	}
	return nil
}

// DiscardedRangeAck is the central's confirmation of a discarded range.
type DiscardedRangeAck struct {
	From   uint64 `json:"from_outbox_id"`
	To     uint64 `json:"to_outbox_id"`
	Reason string `json:"reason"`
}

// Validate checks a discarded range acknowledgement.
func (a DiscardedRangeAck) Validate() error {
	return DiscardedRange{From: a.From, To: a.To, Reason: a.Reason, DiscardedAtMS: 1}.Validate()
}

// TaskCapability is a task type and version enabled on the node. A node only
// advertises task types enabled in its local allowlist.
type TaskCapability struct {
	Type    string `json:"type"`
	Version int    `json:"version"`
}

// OutboxState is the outbox summary the node reports in its heartbeat.
type OutboxState struct {
	OldestPendingID  *uint64          `json:"oldest_pending_outbox_id"`
	NewestAssignedID *uint64          `json:"newest_assigned_outbox_id"`
	PendingCount     int              `json:"pending_count"`
	Discarded        []DiscardedRange `json:"discarded_ranges"`
}

// Validate checks internal consistency of the outbox summary.
func (s OutboxState) Validate() error {
	if s.PendingCount < 0 {
		return invalid(CodeBadRequest, "outbox.pending_count", "must be >= 0")
	}
	if s.PendingCount > 0 {
		if s.OldestPendingID == nil || s.NewestAssignedID == nil {
			return invalid(CodeBadRequest, "outbox", "pending_count > 0 requires oldest_pending_outbox_id and newest_assigned_outbox_id")
		}
		if *s.OldestPendingID == 0 || *s.NewestAssignedID == 0 || *s.OldestPendingID > *s.NewestAssignedID {
			return invalid(CodeBadRequest, "outbox", "oldest_pending_outbox_id must be in [1,newest_assigned_outbox_id]")
		}
	} else if s.OldestPendingID != nil {
		return invalid(CodeBadRequest, "outbox.oldest_pending_outbox_id", "must be null when pending_count is 0")
	}
	if s.NewestAssignedID != nil && *s.NewestAssignedID == 0 {
		return invalid(CodeBadRequest, "outbox.newest_assigned_outbox_id", "must be > 0 when present")
	}
	if len(s.Discarded) > MaxDiscardedRanges {
		return invalid(CodeBadRequest, "outbox.discarded_ranges", "more than %d ranges", MaxDiscardedRanges)
	}
	var prevTo uint64
	for i, r := range s.Discarded {
		if err := r.Validate(); err != nil {
			return invalid(CodeBadRequest, "outbox.discarded_ranges["+itoa(i)+"]", "%v", err)
		}
		if i > 0 && r.From <= prevTo {
			return invalid(CodeBadRequest, "outbox.discarded_ranges", "ranges must be sorted and non-overlapping")
		}
		prevTo = r.To
	}
	return nil
}

// HeartbeatRequest is the signed body of POST /v1/nodes/{node_id}/heartbeat.
// node_id and instance_id travel in headers (and are part of the signature).
type HeartbeatRequest struct {
	BinaryVersion     string           `json:"binary_version"`
	SchemaVersion     string           `json:"schema_version"`
	WireVersion       int              `json:"wire_version"`
	DaemonStartedAtMS int64            `json:"daemon_started_at_ms"`
	LastSampleAtMS    *int64           `json:"last_sample_at_ms"`
	Outbox            OutboxState      `json:"outbox"`
	Capabilities      []TaskCapability `json:"capabilities"`
	ConfigRevision    uint64           `json:"config_revision"`
}

// Validate checks the heartbeat request.
func (r HeartbeatRequest) Validate() error {
	if !ValidVersion(r.BinaryVersion) {
		return invalid(CodeBadRequest, "binary_version", "must be a valid version string")
	}
	if !ValidVersion(r.SchemaVersion) {
		return invalid(CodeBadRequest, "schema_version", "must be a valid version string")
	}
	if err := CheckWireVersion(r.WireVersion); err != nil {
		return err
	}
	if r.DaemonStartedAtMS <= 0 {
		return invalid(CodeBadRequest, "daemon_started_at_ms", "must be > 0")
	}
	if r.LastSampleAtMS != nil && *r.LastSampleAtMS <= 0 {
		return invalid(CodeBadRequest, "last_sample_at_ms", "must be > 0 when present")
	}
	if err := r.Outbox.Validate(); err != nil {
		return err
	}
	seen := make(map[string]bool, len(r.Capabilities))
	for i, c := range r.Capabilities {
		if !CatalogSupports(c.Type, c.Version) {
			return invalid(CodeTaskUnsupportedVersion, "capabilities["+itoa(i)+"]", "unknown capability %s v%d", c.Type, c.Version)
		}
		key := c.Type + "\x00" + itoa(c.Version)
		if seen[key] {
			return invalid(CodeBadRequest, "capabilities", "duplicate capability %s v%d", c.Type, c.Version)
		}
		seen[key] = true
	}
	return nil
}

// HeartbeatResponse is the signed body of a successful heartbeat.
type HeartbeatResponse struct {
	ServerTimeMS   int64               `json:"server_time_ms"`
	AckedDiscarded []DiscardedRangeAck `json:"acked_discarded,omitempty"`
	CentralKeys    []CentralKey        `json:"central_keys,omitempty"`
}

// Validate checks the heartbeat response.
func (r HeartbeatResponse) Validate() error {
	if r.ServerTimeMS <= 0 {
		return invalid(CodeBadRequest, "server_time_ms", "must be > 0")
	}
	for i, a := range r.AckedDiscarded {
		if err := a.Validate(); err != nil {
			return invalid(CodeBadRequest, "acked_discarded["+itoa(i)+"]", "%v", err)
		}
	}
	if len(r.CentralKeys) > 4 {
		return invalid(CodeBadRequest, "central_keys", "must contain at most 4 keys")
	}
	seen := make(map[string]bool, len(r.CentralKeys))
	for i, k := range r.CentralKeys {
		if err := k.Validate(); err != nil {
			return invalid(CodeBadRequest, "central_keys["+itoa(i)+"]", "%v", err)
		}
		if seen[k.KeyID] {
			return invalid(CodeBadRequest, "central_keys", "duplicate key_id %s", k.KeyID)
		}
		seen[k.KeyID] = true
	}
	return nil
}
