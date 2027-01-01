package contract

// Limits are the effective limits the central announces to a node. They may
// be lower than the hard contract limits, never higher.
type Limits struct {
	MaxItemBytes   int `json:"max_item_bytes"`
	MaxBatchItems  int `json:"max_batch_items"`
	MaxBodyBytes   int `json:"max_body_bytes"`
	MaxResultBytes int `json:"max_result_bytes"`
}

// DefaultLimits returns the hard limits of wire version 1.
func DefaultLimits() Limits {
	return Limits{
		MaxItemBytes:   MaxItemBytes,
		MaxBatchItems:  MaxBatchItems,
		MaxBodyBytes:   MaxBodyBytes,
		MaxResultBytes: MaxResultBytes,
	}
}

// Validate checks announced limits against the hard contract limits.
func (l Limits) Validate() error {
	if l.MaxItemBytes <= 0 || l.MaxItemBytes > MaxItemBytes {
		return invalid(CodeBadRequest, "limits.max_item_bytes", "must be in [1,%d]", MaxItemBytes)
	}
	if l.MaxBatchItems <= 0 || l.MaxBatchItems > MaxBatchItems {
		return invalid(CodeBadRequest, "limits.max_batch_items", "must be in [1,%d]", MaxBatchItems)
	}
	if l.MaxBodyBytes <= 0 || l.MaxBodyBytes > MaxBodyBytes {
		return invalid(CodeBadRequest, "limits.max_body_bytes", "must be in [1,%d]", MaxBodyBytes)
	}
	if l.MaxResultBytes <= 0 || l.MaxResultBytes > MaxResultBytes {
		return invalid(CodeBadRequest, "limits.max_result_bytes", "must be in [1,%d]", MaxResultBytes)
	}
	return nil
}

// Tighten returns the stricter of two limits.
func (l Limits) Tighten(other Limits) Limits {
	return Limits{
		MaxItemBytes:   min(l.MaxItemBytes, other.MaxItemBytes),
		MaxBatchItems:  min(l.MaxBatchItems, other.MaxBatchItems),
		MaxBodyBytes:   min(l.MaxBodyBytes, other.MaxBodyBytes),
		MaxResultBytes: min(l.MaxResultBytes, other.MaxResultBytes),
	}
}

// CentralKey is a central signing key announced to nodes. KeyID is the
// SHA-256 fingerprint of the raw Ed25519 public key.
type CentralKey struct {
	KeyID     string `json:"key_id"`
	PublicKey string `json:"public_key"`
}

// Validate checks the key id matches the public key.
func (k CentralKey) Validate() error {
	if err := checkKeyID("key_id", k.KeyID); err != nil {
		return err
	}
	pub, err := DecodePublicKey(k.PublicKey)
	if err != nil {
		return invalid(CodeBadRequest, "public_key", "%v", err)
	}
	if got := KeyIDFromPublicKey(pub); got != k.KeyID {
		return invalid(CodeBadRequest, "key_id", "key_id does not match public_key")
	}
	return nil
}

// EnrollRequest is the body of POST /v1/enroll. The request is signed with
// the node key (domain scout-enroll-v1) and carries the one-time token in the
// Authorization header.
type EnrollRequest struct {
	InstanceID    string `json:"instance_id,omitempty"`
	PublicKey     string `json:"public_key"`
	BinaryVersion string `json:"binary_version"`
	SchemaVersion string `json:"schema_version,omitempty"`
	WireVersion   int    `json:"wire_version"`
}

// Validate checks the enrollment request.
func (r EnrollRequest) Validate() error {
	if err := checkInstanceID("instance_id", r.InstanceID, true); err != nil {
		return err
	}
	if _, err := DecodePublicKey(r.PublicKey); err != nil {
		return invalid(CodeBadRequest, "public_key", "%v", err)
	}
	if !ValidVersion(r.BinaryVersion) {
		return invalid(CodeBadRequest, "binary_version", "must be a valid version string")
	}
	if r.SchemaVersion != "" && !ValidVersion(r.SchemaVersion) {
		return invalid(CodeBadRequest, "schema_version", "must be a valid version string")
	}
	return CheckWireVersion(r.WireVersion)
}

// EnrollResponse is the body of a successful enrollment. CentralKeys are
// pinned by the node; the first one is the active signing key.
type EnrollResponse struct {
	NodeID              string       `json:"node_id"`
	TenantID            string       `json:"tenant_id"`
	GroupID             string       `json:"group_id"`
	WireVersion         int          `json:"wire_version"`
	CentralKeys         []CentralKey `json:"central_keys"`
	Limits              Limits       `json:"limits"`
	HeartbeatIntervalMS int64        `json:"heartbeat_interval_ms"`
	// DedupeWindowMS is the guaranteed idempotency window for
	// (node_id, instance_id, outbox_id), counted from the first time the
	// central records a result for the item. Within the window a resend must
	// return the same result and never reapply the effect.
	//
	// Node rule: an item must not be resent once its age (now - ready_at)
	// exceeds dedupe_window_ms. Unconfirmed items reaching that age are
	// discarded locally and reported as a discarded range (reason retention),
	// so a compliant node can never hit an expired dedupe record. Bounds:
	// [MinDedupeWindowMS, MaxDedupeWindowMS] (30 days .. 366 days).
	DedupeWindowMS  int64  `json:"dedupe_window_ms"`
	MinScoutVersion string `json:"min_scout_version"`
	ServerTimeMS    int64  `json:"server_time_ms"`
}

// Validate checks the enrollment response.
func (r EnrollResponse) Validate() error {
	if err := checkNodeID("node_id", r.NodeID); err != nil {
		return err
	}
	if r.TenantID == "" || len(r.TenantID) > MaxTenantIDLen {
		return invalid(CodeBadRequest, "tenant_id", "must be 1..%d bytes", MaxTenantIDLen)
	}
	if r.GroupID == "" || len(r.GroupID) > MaxGroupIDLen {
		return invalid(CodeBadRequest, "group_id", "must be 1..%d bytes", MaxGroupIDLen)
	}
	if err := CheckWireVersion(r.WireVersion); err != nil {
		return err
	}
	if len(r.CentralKeys) == 0 || len(r.CentralKeys) > 4 {
		return invalid(CodeBadRequest, "central_keys", "must contain 1..4 keys")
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
	if err := r.Limits.Validate(); err != nil {
		return err
	}
	if r.HeartbeatIntervalMS < MinHeartbeatIntervalMS || r.HeartbeatIntervalMS > MaxHeartbeatIntervalMS {
		return invalid(CodeBadRequest, "heartbeat_interval_ms", "must be in [%d,%d]", MinHeartbeatIntervalMS, MaxHeartbeatIntervalMS)
	}
	if r.DedupeWindowMS < MinDedupeWindowMS || r.DedupeWindowMS > MaxDedupeWindowMS {
		return invalid(CodeBadRequest, "dedupe_window_ms", "must be in [%d,%d]", MinDedupeWindowMS, MaxDedupeWindowMS)
	}
	if !ValidVersion(r.MinScoutVersion) {
		return invalid(CodeBadRequest, "min_scout_version", "must be a valid version string")
	}
	if r.ServerTimeMS <= 0 {
		return invalid(CodeBadRequest, "server_time_ms", "must be > 0")
	}
	return nil
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}
