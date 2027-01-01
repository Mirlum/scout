// Package contract defines the observable wire contract between Scout nodes
// and the central service: message types, limits, error codes, the task
// catalog, signing helpers and the versioned fixtures.
//
// It depends only on the Go standard library and never imports daemon or
// storage code. Both the node and the central import this same module.
package contract

// WireVersion is the version of the wire protocol described by this module.
// It is independent of Scout's local CLI contract_version and of the buffer
// schema_version.
const WireVersion = 1

// SupportedWireVersions lists the wire versions this module can speak.
var SupportedWireVersions = []int{1}

// Wire header and path conventions.
const (
	// HeaderWire carries the decimal wire version on every request.
	HeaderWire = "X-Scout-Wire"
	// HeaderNode carries the central-issued node_id on authenticated requests.
	HeaderNode = "X-Scout-Node"
	// HeaderInstance carries the buffer instance_id on authenticated requests.
	HeaderInstance = "X-Scout-Instance"
	// HeaderKeyID carries the node key_id that signed the request.
	HeaderKeyID = "X-Scout-Key-Id"
	// HeaderTimestamp carries the sender's Unix time in milliseconds.
	HeaderTimestamp = "X-Scout-Timestamp"
	// HeaderNonce carries a 128-bit random nonce as 32 lowercase hex chars.
	HeaderNonce = "X-Scout-Nonce"
	// HeaderSignature carries the base64 Ed25519 request signature.
	HeaderSignature = "X-Scout-Signature"

	// HeaderEnrollToken is the standard Authorization header used only by
	// enrollment: "Scout-Enroll <one-time-token>".
	HeaderEnrollToken = "Authorization"
	EnrollTokenPrefix = "Scout-Enroll "

	// Response authentication headers, always signed by a central key.
	HeaderCentralKeyID     = "X-Scout-Central-Key-Id"
	HeaderCentralTimestamp = "X-Scout-Central-Timestamp"
	HeaderCentralNonce     = "X-Scout-Central-Nonce"
	HeaderCentralSignature = "X-Scout-Central-Signature"
)

// Wire messages must be decoded with DecodeStrict and serialized with
// MarshalWire on both sides. Because DecodeStrict rejects unknown fields,
// adding any field to an existing message is a wire-breaking change (new
// wire_version); only new error codes, fixtures and catalog task types /
// negotiated task versions are additive within a wire version.

// Paths are the only request paths of wire version 1. Query strings are not
// used; all parameters travel in the body or in path segments.
const (
	pathEnroll     = "/v1/enroll"
	pathNodePrefix = "/v1/nodes/"
)

// PathEnroll returns the enrollment path.
func PathEnroll() string { return pathEnroll }

// PathHeartbeat returns the heartbeat path for nodeID.
func PathHeartbeat(nodeID string) string { return pathNodePrefix + nodeID + "/heartbeat" }

// PathOutbox returns the outbox push path for nodeID.
func PathOutbox(nodeID string) string { return pathNodePrefix + nodeID + "/outbox" }

// PathTasksPoll returns the task long-poll path for nodeID.
func PathTasksPoll(nodeID string) string { return pathNodePrefix + nodeID + "/tasks/poll" }

// PathTaskResult returns the task result path for nodeID and taskID.
func PathTaskResult(nodeID, taskID string) string {
	return pathNodePrefix + nodeID + "/tasks/" + taskID + "/result"
}

// PathKeyRotation returns the node key rotation path for nodeID.
func PathKeyRotation(nodeID string) string { return pathNodePrefix + nodeID + "/key-rotation" }

// Hard limits and timing constants of wire version 1. A central may announce
// lower limits in its enrollment response, never higher ones.
const (
	// MaxItemBytes is the maximum size of a single outbox payload as compact
	// UTF-8 JSON, measured in raw bytes as sent.
	MaxItemBytes = 8192
	// MaxBatchItems is the maximum number of items in one outbox push.
	MaxBatchItems = 256
	// MaxBodyBytes is the maximum HTTP body size, checked before decoding.
	MaxBodyBytes = 1 << 20 // 1 MiB
	// MaxResultBytes is the maximum size of a serialized task result.
	MaxResultBytes = 8192
	// MaxMessageBytes is the maximum length of a human-readable message
	// (error or task result). Messages are untrusted, short and redacted.
	MaxMessageBytes = 512
	// MaxTasksPerPoll is the maximum number of tasks returned by one poll.
	MaxTasksPerPoll = 16

	// SignatureWindowMS is the accepted clock skew for signed messages.
	SignatureWindowMS int64 = 300_000
	// HeartbeatIntervalMS is the default heartbeat cadence.
	HeartbeatIntervalMS int64 = 30_000
	// HeartbeatGraceMS is the grace added on top of three missed heartbeats.
	HeartbeatGraceMS int64 = 15_000
	// UnreachableAfterMS is the default liveness window: 3 * interval + grace.
	UnreachableAfterMS = 3*HeartbeatIntervalMS + HeartbeatGraceMS
	// StaleAfterMS is the default sample freshness window (15 minutes).
	StaleAfterMS int64 = 15 * 60 * 1000
	// MaxTaskPollWaitMS is the maximum long-poll wait a node may request.
	MaxTaskPollWaitMS int64 = 30_000
	// MinDedupeWindowMS is the minimum dedupe window a central may announce:
	// 30 days, matching the default outbox retention horizon.
	MinDedupeWindowMS int64 = 30 * 24 * 60 * 60 * 1000
	// MaxDedupeWindowMS is the maximum dedupe window a central may announce:
	// 366 days.
	MaxDedupeWindowMS int64 = 366 * 24 * 60 * 60 * 1000
	// MinHeartbeatIntervalMS and MaxHeartbeatIntervalMS bound the interval a
	// central may announce at enrollment.
	MinHeartbeatIntervalMS int64 = 1_000
	MaxHeartbeatIntervalMS int64 = 600_000
)

// CheckWireVersion validates a wire version against the supported set.
func CheckWireVersion(v int) error {
	for _, s := range SupportedWireVersions {
		if v == s {
			return nil
		}
	}
	return invalid(CodeWireVersionUnsupported, "wire_version", "wire version %d is not supported (supported: %v)", v, SupportedWireVersions)
}

// Identity and field size bounds.
const (
	MaxNodeIDLen     = 64
	MaxTaskIDLen     = 64
	MaxVersionLen    = 64
	MaxTenantIDLen   = 64
	MaxGroupIDLen    = 64
	MaxNonceLen      = 32 // 128 bits as lowercase hex
	InstanceIDLen    = 32 // 128 bits as lowercase hex
	KeyIDHexLen      = 64 // SHA-256 as lowercase hex
	Ed25519KeySize   = 32
	Ed25519SigSize   = 64
	MaxRetryAfterMS  = 24 * 60 * 60 * 1000
	MaxConfigMessage = MaxMessageBytes
)
