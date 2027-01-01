package contract

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
)

// TaskResult terminal statuses.
const (
	ResultSucceeded = "succeeded"
	ResultFailed    = "failed"
	ResultRejected  = "rejected"
)

// Task is a central-signed command delivered to a node. Args are validated
// against the catalog before any effect.
//
// The signature covers every field except Signature itself. Args are hashed as
// their compact JSON bytes (json.Compact: insignificant whitespace removed).
// Compaction does NOT normalise key order, duplicate keys or string escape
// sequences; duplicate keys are rejected earlier by DecodeStrict. Signers must
// serialise wire messages with MarshalWire (no HTML escaping) so the bytes of
// Args on the wire are exactly the bytes that were signed.
type Task struct {
	TaskID       string          `json:"task_id"`
	Type         string          `json:"type"`
	Version      int             `json:"version"`
	Args         json.RawMessage `json:"args"`
	IssuedAtMS   int64           `json:"issued_at_ms"`
	ExpiresAtMS  int64           `json:"expires_at_ms"`
	CentralKeyID string          `json:"central_key_id"`
	Signature    string          `json:"signature"`
}

// SigningInput returns the canonical input covered by the task signature.
func (t Task) SigningInput() TaskSignInput {
	return TaskSignInput{
		TaskID:       t.TaskID,
		Type:         t.Type,
		Version:      t.Version,
		IssuedAtMS:   t.IssuedAtMS,
		ExpiresAtMS:  t.ExpiresAtMS,
		CentralKeyID: t.CentralKeyID,
		Args:         t.Args,
	}
}

// SigningString returns the exact byte string covered by the signature.
func (t Task) SigningString() string { return TaskSigningString(t.SigningInput()) }

// SignTask seals the task with the central private key and stamps the
// matching central_key_id. Args are compacted in place (json.Compact) before
// signing so the signed bytes are the compact form that Verify hashes. Stamp
// with MarshalWire before sending so no HTML escaping changes them.
func SignTask(priv ed25519.PrivateKey, t *Task) error {
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return invalid(CodeBadRequest, "signature", "private key has no Ed25519 public key")
	}
	t.Args = compactJSON(t.Args)
	t.CentralKeyID = KeyIDFromPublicKey(pub)
	t.Signature = Sign(priv, t.SigningString())
	return nil
}

// Validate checks the task shape, catalog membership and arguments. It does
// not verify the signature (see Verify).
func (t Task) Validate() error {
	if err := checkTaskID("task_id", t.TaskID); err != nil {
		return err
	}
	if !CatalogSupports(t.Type, t.Version) {
		if _, ok := catalogTask(t.Type); !ok {
			return invalid(CodeTaskUnknownType, "type", "unknown task type %q", t.Type)
		}
		return invalid(CodeTaskUnsupportedVersion, "version", "unsupported version %d for %s", t.Version, t.Type)
	}
	if err := checkKeyID("central_key_id", t.CentralKeyID); err != nil {
		return err
	}
	if t.IssuedAtMS <= 0 {
		return invalid(CodeBadRequest, "issued_at_ms", "must be > 0")
	}
	if t.ExpiresAtMS <= t.IssuedAtMS {
		return invalid(CodeBadRequest, "expires_at_ms", "must be greater than issued_at_ms")
	}
	if len(bytes.TrimSpace(t.Args)) == 0 {
		return invalid(CodeTaskArgsInvalid, "args", "is required")
	}
	if !json.Valid(t.Args) {
		return invalid(CodeTaskArgsInvalid, "args", "is not valid JSON")
	}
	if err := ValidateTaskArgs(t.Type, t.Version, t.Args); err != nil {
		return err
	}
	sig, err := base64.StdEncoding.DecodeString(t.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return invalid(CodeBadRequest, "signature", "must be a base64 Ed25519 signature")
	}
	return nil
}

// Verify checks the task signature against pub and that pub matches
// CentralKeyID.
func (t Task) Verify(pub ed25519.PublicKey) bool {
	if KeyIDFromPublicKey(pub) != t.CentralKeyID {
		return false
	}
	return Verify(pub, t.SigningString(), t.Signature)
}

// TaskPollRequest is the signed body of the task long-poll.
type TaskPollRequest struct {
	WaitMS int64 `json:"wait_ms"`
}

// Validate checks the requested wait.
func (r TaskPollRequest) Validate() error {
	if r.WaitMS < 0 || r.WaitMS > MaxTaskPollWaitMS {
		return invalid(CodeBadRequest, "wait_ms", "must be in [0,%d]", MaxTaskPollWaitMS)
	}
	return nil
}

// TaskPollResponse is the signed body of a long-poll that returns tasks. An
// empty poll is answered with 204 and no body.
type TaskPollResponse struct {
	Tasks []Task `json:"tasks"`
}

// Validate checks a poll response.
func (r TaskPollResponse) Validate() error {
	if len(r.Tasks) == 0 {
		return invalid(CodeBadRequest, "tasks", "must contain at least one task (204 is used for an empty poll)")
	}
	if len(r.Tasks) > MaxTasksPerPoll {
		return invalid(CodeBadRequest, "tasks", "at most %d tasks per poll", MaxTasksPerPoll)
	}
	seen := make(map[string]bool, len(r.Tasks))
	for i, t := range r.Tasks {
		if err := t.Validate(); err != nil {
			return err
		}
		if seen[t.TaskID] {
			return invalid(CodeBadRequest, "tasks", "duplicate task_id %s", t.TaskID)
		}
		seen[t.TaskID] = true
		_ = i
	}
	return nil
}

// TaskResult is the terminal outcome a node reports for a task. Data is typed
// by the task type and bounded by the effective result size limit.
type TaskResult struct {
	TaskID       string          `json:"task_id"`
	Status       string          `json:"status"`
	ErrorCode    string          `json:"error_code,omitempty"`
	Message      string          `json:"message,omitempty"`
	StartedAtMS  *int64          `json:"started_at_ms,omitempty"`
	FinishedAtMS int64           `json:"finished_at_ms"`
	Data         json.RawMessage `json:"data,omitempty"`
}

// ValidateShape checks the fields common to every task result.
func (r TaskResult) ValidateShape() error {
	if err := checkTaskID("task_id", r.TaskID); err != nil {
		return err
	}
	switch r.Status {
	case ResultSucceeded, ResultFailed, ResultRejected:
	default:
		return invalid(CodeBadRequest, "status", "must be succeeded|failed|rejected")
	}
	if r.FinishedAtMS <= 0 {
		return invalid(CodeBadRequest, "finished_at_ms", "must be > 0")
	}
	if r.StartedAtMS != nil {
		if *r.StartedAtMS <= 0 || *r.StartedAtMS > r.FinishedAtMS {
			return invalid(CodeBadRequest, "started_at_ms", "must be in [1,finished_at_ms]")
		}
	}
	if err := validateMessage("message", r.Message); err != nil {
		return err
	}
	switch r.Status {
	case ResultSucceeded:
		if r.ErrorCode != "" {
			return invalid(CodeBadRequest, "error_code", "must be empty for succeeded")
		}
	case ResultFailed, ResultRejected:
		if r.ErrorCode == "" {
			return invalid(CodeBadRequest, "error_code", "is required for %s", r.Status)
		}
		if !ValidErrorCode(r.ErrorCode) {
			return invalid(CodeBadRequest, "error_code", "unknown error code %q", r.ErrorCode)
		}
	}
	return nil
}

// ValidateTaskResult checks a task result for the given task type/version and
// result size limit. maxResultBytes <= 0 means the hard limit.
func ValidateTaskResult(taskType string, taskVersion int, r TaskResult, maxResultBytes int) error {
	if !CatalogSupports(taskType, taskVersion) {
		if _, ok := catalogTask(taskType); !ok {
			return invalid(CodeTaskUnknownType, "type", "unknown task type %q", taskType)
		}
		return invalid(CodeTaskUnsupportedVersion, "version", "unsupported version %d for %s", taskVersion, taskType)
	}
	if maxResultBytes <= 0 {
		maxResultBytes = MaxResultBytes
	}
	if err := r.ValidateShape(); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return invalid(CodeBadRequest, "result", "cannot be encoded")
	}
	if len(raw) > maxResultBytes {
		return invalid(CodePayloadTooLarge, "result", "result is %d bytes, limit %d", len(raw), maxResultBytes)
	}
	dataEmpty := len(bytes.TrimSpace(r.Data)) == 0 || bytes.Equal(bytes.TrimSpace(r.Data), []byte("null"))
	if r.Status == ResultSucceeded {
		if dataEmpty {
			return invalid(CodeBadRequest, "data", "is required for succeeded")
		}
		if err := validateResultData(taskType, taskVersion, r.Data); err != nil {
			return err
		}
	} else if !dataEmpty {
		return invalid(CodeBadRequest, "data", "must be absent for %s", r.Status)
	}
	return nil
}

// TaskResultResponse is the signed body of a recorded task result upload.
type TaskResultResponse struct {
	Status string `json:"status"` // recorded | duplicate
}

// Validate checks the result upload response.
func (r TaskResultResponse) Validate() error {
	if r.Status != "recorded" && r.Status != "duplicate" {
		return invalid(CodeBadRequest, "status", "must be recorded|duplicate")
	}
	return nil
}
