// Package contracttest runs the normative contract fixtures shipped by the
// contract module: signing vectors, valid/invalid messages and pure eval
// cases.
//
// The node and the central execute the same suite:
//
//	func TestContract(t *testing.T) { contracttest.Run(t) }
package contracttest

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mirlum/scout-contract/contract"
	"github.com/mirlum/scout-contract/eval"
)

// Run executes every fixture of the embedded wire version.
func Run(t *testing.T) {
	t.Helper()
	read := func(name string) []byte {
		t.Helper()
		b, err := contract.FixturesFS.ReadFile(contract.FixturesDir + "/" + name)
		if err != nil {
			t.Fatalf("contracttest: reading fixture %s: %v", name, err)
		}
		return b
	}
	runOperations(t, read("operations.json"))
	runSigning(t, read("signing.json"))
	runMessages(t, read("messages.json"))
	runEval(t, read("eval.json"))
}

// runOperations enforces that the normative HTTP method + path table shipped
// as a fixture matches contract.Operations(), the method constants and the
// concrete path builders. Because the method is part of the signed canonical
// string, changing it must show up here (and in the fixture) explicitly.
func runOperations(t *testing.T, raw []byte) {
	t.Helper()
	var file struct {
		WireVersion int                  `json:"wire_version"`
		Operations  []contract.Operation `json:"operations"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("operations fixture: %v", err)
	}
	if file.WireVersion != contract.WireVersion {
		t.Fatalf("operations fixture wire_version %d != contract %d", file.WireVersion, contract.WireVersion)
	}
	got := contract.Operations()
	if !reflect.DeepEqual(got, file.Operations) {
		t.Fatalf("contract.Operations() differs from the normative fixture:\n got: %+v\nwant: %+v", got, file.Operations)
	}
	wantMethods := map[string]string{
		contract.OperationEnroll:      contract.MethodEnroll,
		contract.OperationHeartbeat:   contract.MethodHeartbeat,
		contract.OperationOutboxPush:  contract.MethodOutboxPush,
		contract.OperationTaskPoll:    contract.MethodTaskPoll,
		contract.OperationTaskResult:  contract.MethodTaskResult,
		contract.OperationKeyRotation: contract.MethodKeyRotation,
	}
	const nodeID, taskID = "node_1", "task_1"
	for _, op := range file.Operations {
		t.Run("operations/"+op.Name, func(t *testing.T) {
			if want, ok := wantMethods[op.Name]; !ok || op.Method != want {
				t.Errorf("method = %q, want %q", op.Method, want)
			}
			if op.Method == "" {
				t.Errorf("empty method")
			}
			concrete := strings.ReplaceAll(strings.ReplaceAll(op.Path, "{node_id}", nodeID), "{task_id}", taskID)
			var wantPath string
			switch op.Name {
			case contract.OperationEnroll:
				wantPath = contract.PathEnroll()
			case contract.OperationHeartbeat:
				wantPath = contract.PathHeartbeat(nodeID)
			case contract.OperationOutboxPush:
				wantPath = contract.PathOutbox(nodeID)
			case contract.OperationTaskPoll:
				wantPath = contract.PathTasksPoll(nodeID)
			case contract.OperationTaskResult:
				wantPath = contract.PathTaskResult(nodeID, taskID)
			case contract.OperationKeyRotation:
				wantPath = contract.PathKeyRotation(nodeID)
			default:
				t.Errorf("unknown operation name %q in fixture", op.Name)
			}
			if concrete != wantPath {
				t.Errorf("path template %q resolves to %q, want builder output %q", op.Path, concrete, wantPath)
			}
			gotOp, ok := contract.OperationFor(op.Name)
			if !ok || gotOp != op {
				t.Errorf("OperationFor(%q) = %+v, %v; want %+v", op.Name, gotOp, ok, op)
			}
		})
	}
	// Returned slice must be a copy: mutating it cannot change the table.
	got[0].Method = "GET"
	if again := contract.Operations(); again[0].Method != contract.MethodEnroll {
		t.Fatal("Operations() does not return a copy")
	}
}

func seedKey(t *testing.T, seedHex string) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	seed, err := hex.DecodeString(seedHex)
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatalf("invalid seed_hex: %v", err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("no public key")
	}
	return priv, pub
}

func runSigning(t *testing.T, raw []byte) {
	t.Helper()
	type reqVec struct {
		Name          string `json:"name"`
		SeedHex       string `json:"seed_hex"`
		KeyID         string `json:"key_id"`
		Method        string `json:"method"`
		Path          string `json:"path"`
		WireVersion   int    `json:"wire_version"`
		NodeID        string `json:"node_id"`
		InstanceID    string `json:"instance_id"`
		TimestampMS   int64  `json:"timestamp_ms"`
		Nonce         string `json:"nonce"`
		Body          string `json:"body"`
		SigningString string `json:"signing_string"`
		Signature     string `json:"signature"`
	}
	type enrollVec struct {
		Name          string `json:"name"`
		SeedHex       string `json:"seed_hex"`
		KeyID         string `json:"key_id"`
		Token         string `json:"token"`
		WireVersion   int    `json:"wire_version"`
		InstanceID    string `json:"instance_id"`
		TimestampMS   int64  `json:"timestamp_ms"`
		Nonce         string `json:"nonce"`
		Body          string `json:"body"`
		SigningString string `json:"signing_string"`
		Signature     string `json:"signature"`
	}
	type respVec struct {
		Name          string `json:"name"`
		SeedHex       string `json:"seed_hex"`
		KeyID         string `json:"key_id"`
		Status        int    `json:"status"`
		RequestNonce  string `json:"request_nonce"`
		TimestampMS   int64  `json:"timestamp_ms"`
		Body          string `json:"body"`
		SigningString string `json:"signing_string"`
		Signature     string `json:"signature"`
	}
	type taskVec struct {
		Name          string          `json:"name"`
		SeedHex       string          `json:"seed_hex"`
		TaskID        string          `json:"task_id"`
		Type          string          `json:"type"`
		Version       int             `json:"version"`
		Args          json.RawMessage `json:"args"`
		IssuedAtMS    int64           `json:"issued_at_ms"`
		ExpiresAtMS   int64           `json:"expires_at_ms"`
		CentralKeyID  string          `json:"central_key_id"`
		SigningString string          `json:"signing_string"`
		Signature     string          `json:"signature"`
	}
	type rotVec struct {
		Name          string `json:"name"`
		OldSeedHex    string `json:"old_seed_hex"`
		NewSeedHex    string `json:"new_seed_hex"`
		NodeID        string `json:"node_id"`
		OldKeyID      string `json:"old_key_id"`
		NewKeyID      string `json:"new_key_id"`
		NewPublicKey  string `json:"new_public_key"`
		WireVersion   int    `json:"wire_version"`
		TimestampMS   int64  `json:"timestamp_ms"`
		Nonce         string `json:"nonce"`
		SigningString string `json:"signing_string"`
		OldSignature  string `json:"old_signature"`
		NewSignature  string `json:"new_signature"`
	}
	var file struct {
		WireVersion int         `json:"wire_version"`
		Requests    []reqVec    `json:"requests"`
		Enrolls     []enrollVec `json:"enrolls"`
		Responses   []respVec   `json:"responses"`
		Tasks       []taskVec   `json:"tasks"`
		Rotations   []rotVec    `json:"rotations"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("signing fixtures: %v", err)
	}
	if file.WireVersion != contract.WireVersion {
		t.Fatalf("signing fixtures wire_version %d != contract %d", file.WireVersion, contract.WireVersion)
	}
	for _, c := range file.Requests {
		c := c
		t.Run("signing/"+c.Name, func(t *testing.T) {
			priv, pub := seedKey(t, c.SeedHex)
			if got := contract.KeyIDFromPublicKey(pub); got != c.KeyID {
				t.Errorf("key_id = %s, want %s", got, c.KeyID)
			}
			in := contract.RequestSignInput{
				Method: c.Method, Path: c.Path, WireVersion: c.WireVersion,
				NodeID: c.NodeID, InstanceID: c.InstanceID, KeyID: c.KeyID,
				TimestampMS: c.TimestampMS, Nonce: c.Nonce, Body: []byte(c.Body),
			}
			if got := contract.RequestSigningString(in); got != c.SigningString {
				t.Errorf("signing string mismatch:\n got: %q\nwant: %q", got, c.SigningString)
			}
			if got := contract.Sign(priv, c.SigningString); got != c.Signature {
				t.Errorf("signature mismatch:\n got: %s\nwant: %s", got, c.Signature)
			}
			if !contract.Verify(pub, c.SigningString, c.Signature) {
				t.Error("Verify rejected the fixture signature")
			}
			if contract.Verify(pub, c.SigningString+"x", c.Signature) {
				t.Error("Verify accepted a tampered message")
			}
			in.Body = append(in.Body, 'x')
			if contract.RequestSigningString(in) == c.SigningString {
				t.Error("changing the body did not change the signing string")
			}
		})
	}
	for _, c := range file.Enrolls {
		c := c
		t.Run("signing/"+c.Name, func(t *testing.T) {
			priv, pub := seedKey(t, c.SeedHex)
			if got := contract.KeyIDFromPublicKey(pub); got != c.KeyID {
				t.Errorf("key_id = %s, want %s", got, c.KeyID)
			}
			in := contract.EnrollSignInput{
				Token: c.Token, WireVersion: c.WireVersion, InstanceID: c.InstanceID,
				KeyID: c.KeyID, TimestampMS: c.TimestampMS, Nonce: c.Nonce, Body: []byte(c.Body),
			}
			if got := contract.EnrollSigningString(in); got != c.SigningString {
				t.Errorf("enroll signing string mismatch")
			}
			if got := contract.Sign(priv, c.SigningString); got != c.Signature {
				t.Errorf("enroll signature mismatch")
			}
			if !contract.Verify(pub, c.SigningString, c.Signature) {
				t.Error("Verify rejected the fixture signature")
			}
			if strings.Contains(c.SigningString, c.Token) {
				t.Error("enroll signing string leaks the token")
			}
		})
	}
	for _, c := range file.Responses {
		c := c
		t.Run("signing/"+c.Name, func(t *testing.T) {
			priv, pub := seedKey(t, c.SeedHex)
			if got := contract.KeyIDFromPublicKey(pub); got != c.KeyID {
				t.Errorf("key_id = %s, want %s", got, c.KeyID)
			}
			in := contract.ResponseSignInput{
				Status: c.Status, RequestNonce: c.RequestNonce, KeyID: c.KeyID,
				TimestampMS: c.TimestampMS, Body: []byte(c.Body),
			}
			if got := contract.ResponseSigningString(in); got != c.SigningString {
				t.Errorf("response signing string mismatch")
			}
			if got := contract.Sign(priv, c.SigningString); got != c.Signature {
				t.Errorf("response signature mismatch")
			}
			if !contract.Verify(pub, c.SigningString, c.Signature) {
				t.Error("Verify rejected the fixture signature")
			}
		})
	}
	for _, c := range file.Tasks {
		c := c
		t.Run("signing/"+c.Name, func(t *testing.T) {
			_, pub := seedKey(t, c.SeedHex)
			task := contract.Task{
				TaskID: c.TaskID, Type: c.Type, Version: c.Version, Args: c.Args,
				IssuedAtMS: c.IssuedAtMS, ExpiresAtMS: c.ExpiresAtMS,
				CentralKeyID: c.CentralKeyID, Signature: c.Signature,
			}
			if got := contract.KeyIDFromPublicKey(pub); got != c.CentralKeyID {
				t.Errorf("central key id mismatch")
			}
			if got := task.SigningString(); got != c.SigningString {
				t.Errorf("task signing string mismatch")
			}
			if !task.Verify(pub) {
				t.Error("task signature verification failed")
			}
			tampered := task
			tampered.Args = json.RawMessage(`{"tampered":true}`)
			if tampered.Verify(pub) {
				t.Error("task with tampered args verified")
			}
			if task.Verify(pub[:31]) {
				t.Error("unexpected verify")
			}
		})
	}
	for _, c := range file.Rotations {
		c := c
		t.Run("signing/"+c.Name, func(t *testing.T) {
			oldPriv, oldPub := seedKey(t, c.OldSeedHex)
			_, newPub := seedKey(t, c.NewSeedHex)
			if got := contract.KeyIDFromPublicKey(oldPub); got != c.OldKeyID {
				t.Errorf("old key id mismatch")
			}
			if got := contract.KeyIDFromPublicKey(newPub); got != c.NewKeyID {
				t.Errorf("new key id mismatch")
			}
			r := contract.KeyRotationRequest{
				NewKeyID: c.NewKeyID, NewPublicKey: c.NewPublicKey,
				OldSignature: c.OldSignature, NewSignature: c.NewSignature,
				TimestampMS: c.TimestampMS, Nonce: c.Nonce,
			}
			if got := r.SigningString(c.NodeID, c.OldKeyID, c.WireVersion); got != c.SigningString {
				t.Errorf("rotation signing string mismatch")
			}
			if err := r.Validate(); err != nil {
				t.Errorf("rotation Validate: %v", err)
			}
			if !r.Verify(oldPub, c.NodeID, c.OldKeyID, c.WireVersion) {
				t.Error("rotation dual signature verification failed")
			}
			_ = oldPriv
			bad := r
			bad.NewSignature = contract.Sign(oldPriv, c.SigningString)
			if bad.Verify(oldPub, c.NodeID, c.OldKeyID, c.WireVersion) {
				t.Error("rotation with old key signing twice verified")
			}
		})
	}
}

func runMessages(t *testing.T, raw []byte) {
	t.Helper()
	type msgCase struct {
		Name              string          `json:"name"`
		Kind              string          `json:"kind"`
		Valid             bool            `json:"valid"`
		ErrorCode         string          `json:"error_code,omitempty"`
		TaskType          string          `json:"task_type,omitempty"`
		TaskVersion       int             `json:"task_version,omitempty"`
		ExpectedItemCodes []string        `json:"expected_item_codes,omitempty"`
		Request           json.RawMessage `json:"request_json,omitempty"`
		JSON              json.RawMessage `json:"json"`
	}
	var file struct {
		WireVersion int       `json:"wire_version"`
		Cases       []msgCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("message fixtures: %v", err)
	}
	if file.WireVersion != contract.WireVersion {
		t.Fatalf("message fixtures wire_version %d != contract %d", file.WireVersion, contract.WireVersion)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no message fixtures")
	}
	for _, c := range file.Cases {
		c := c
		t.Run("messages/"+c.Name, func(t *testing.T) {
			if c.Kind == "outbox_push_items" {
				checkOutboxPushItems(t, c.JSON, c.ExpectedItemCodes)
				return
			}
			err := validateMessageCase(c.Kind, c.TaskType, c.TaskVersion, c.Request, c.JSON)
			if c.Valid {
				if err != nil {
					t.Fatalf("expected valid, got error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected invalid (%s), got valid", c.ErrorCode)
			}
			if c.ErrorCode != "" && string(contract.ErrorCodeOf(err)) != c.ErrorCode {
				t.Fatalf("error code = %q, want %q (err: %v)", contract.ErrorCodeOf(err), c.ErrorCode, err)
			}
		})
	}
}

// checkOutboxPushItems exercises the batch/item split: the envelope must be
// valid and each item is validated independently. ExpectedItemCodes is
// aligned with the items; an empty entry means the item is valid.
func checkOutboxPushItems(t *testing.T, raw json.RawMessage, want []string) {
	t.Helper()
	var req contract.OutboxPushRequest
	if err := contract.DecodeStrict(raw, &req); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := req.ValidateEnvelope(contract.DefaultLimits()); err != nil {
		t.Fatalf("envelope must be valid for a mixed batch: %v", err)
	}
	errs := req.ValidateItemsWithLimits(contract.DefaultLimits())
	if len(errs) != len(want) {
		t.Fatalf("got %d item results, want %d", len(errs), len(want))
	}
	for i, err := range errs {
		got := ""
		if err != nil {
			got = string(contract.ErrorCodeOf(err))
			if got == "" {
				got = "error"
			}
		}
		if got != want[i] {
			t.Errorf("item %d (outbox_id=%d): code %q, want %q (err=%v)", i, req.Items[i].OutboxID, got, want[i], err)
		}
	}
}

func validateMessageCase(kind, taskType string, taskVersion int, reqRaw, raw json.RawMessage) error {
	decode := func(dst any) error {
		if err := contract.DecodeStrict(raw, dst); err != nil {
			return err
		}
		return nil
	}
	switch kind {
	case "enroll_request":
		var v contract.EnrollRequest
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "enroll_response":
		var v contract.EnrollResponse
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "heartbeat_request":
		var v contract.HeartbeatRequest
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "heartbeat_response":
		var v contract.HeartbeatResponse
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "outbox_item":
		var v contract.OutboxItem
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "outbox_push_request":
		// Batch-level (envelope) validation only: an invalid item inside a
		// valid envelope is handled per item, not here.
		var v contract.OutboxPushRequest
		if err := decode(&v); err != nil {
			return err
		}
		return v.ValidateEnvelope(contract.DefaultLimits())
	case "outbox_push_response":
		var v contract.OutboxPushResponse
		if err := decode(&v); err != nil {
			return err
		}
		var req contract.OutboxPushRequest
		if err := contract.DecodeStrict(reqRaw, &req); err != nil {
			return fmt.Errorf("decode request: %w", err)
		}
		return v.Validate(req)
	case "task":
		var v contract.Task
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "task_poll_request":
		var v contract.TaskPollRequest
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "task_poll_response":
		var v contract.TaskPollResponse
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "task_result":
		var v contract.TaskResult
		if err := decode(&v); err != nil {
			return err
		}
		return contract.ValidateTaskResult(taskType, taskVersion, v, 0)
	case "task_result_response":
		var v contract.TaskResultResponse
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "key_rotation_request":
		var v contract.KeyRotationRequest
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "key_rotation_response":
		var v contract.KeyRotationResponse
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	case "error_response":
		var v contract.ErrorResponse
		if err := decode(&v); err != nil {
			return err
		}
		return v.Validate()
	default:
		return fmt.Errorf("unknown fixture kind %q", kind)
	}
}

func runEval(t *testing.T, raw []byte) {
	t.Helper()
	type evalCase struct {
		Name        string                    `json:"name"`
		Fn          string                    `json:"fn"`
		Input       *eval.LivenessInput       `json:"input,omitempty"`
		NowMS       int64                     `json:"now_ms,omitempty"`
		Thresholds  *eval.Thresholds          `json:"thresholds,omitempty"`
		Start       uint64                    `json:"start,omitempty"`
		TerminalIDs []uint64                  `json:"terminal_ids,omitempty"`
		Discarded   []contract.DiscardedRange `json:"discarded,omitempty"`
		Status      string                    `json:"status,omitempty"`
		Retryable   bool                      `json:"retryable,omitempty"`
		ExpiresAtMS int64                     `json:"expires_at_ms,omitempty"`
		DesiredRev  uint64                    `json:"desired_revision,omitempty"`
		AppliedRev  uint64                    `json:"applied_revision,omitempty"`
		Expected    json.RawMessage           `json:"expected"`
	}
	var file struct {
		WireVersion int        `json:"wire_version"`
		Cases       []evalCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("eval fixtures: %v", err)
	}
	if file.WireVersion != contract.WireVersion {
		t.Fatalf("eval fixtures wire_version %d != contract %d", file.WireVersion, contract.WireVersion)
	}
	for _, c := range file.Cases {
		c := c
		t.Run("eval/"+c.Name, func(t *testing.T) {
			switch c.Fn {
			case "liveness":
				if c.Input == nil {
					t.Fatal("liveness case without input")
				}
				th := eval.DefaultThresholds()
				if c.Thresholds != nil {
					th = *c.Thresholds
				}
				got := eval.Liveness(*c.Input, c.NowMS, th)
				var want eval.LivenessResult
				if err := json.Unmarshal(c.Expected, &want); err != nil {
					t.Fatalf("bad expected: %v", err)
				}
				if got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			case "watermark":
				got := eval.Watermark(c.Start, c.TerminalIDs, c.Discarded)
				var want uint64
				if err := json.Unmarshal(c.Expected, &want); err != nil {
					t.Fatalf("bad expected: %v", err)
				}
				if got != want {
					t.Fatalf("got %d, want %d", got, want)
				}
			case "item_disposition":
				got, ok := eval.ItemDispositionFor(c.Status, c.Retryable)
				if !ok {
					t.Fatal("unknown status")
				}
				var want eval.ItemDisposition
				if err := json.Unmarshal(c.Expected, &want); err != nil {
					t.Fatalf("bad expected: %v", err)
				}
				if got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			case "task_expired":
				got := eval.TaskExpired(contract.Task{ExpiresAtMS: c.ExpiresAtMS}, c.NowMS)
				var want bool
				if err := json.Unmarshal(c.Expected, &want); err != nil {
					t.Fatalf("bad expected: %v", err)
				}
				if got != want {
					t.Fatalf("got %v, want %v", got, want)
				}
			case "drift":
				got := eval.Drift(c.DesiredRev, c.AppliedRev)
				var want eval.DriftResult
				if err := json.Unmarshal(c.Expected, &want); err != nil {
					t.Fatalf("bad expected: %v", err)
				}
				if got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			default:
				t.Fatalf("unknown eval fn %q", c.Fn)
			}
		})
	}
}

// RunCaseSummary is a small helper for consumers that want a count without a
// *testing.T (for example to log coverage in CI).
func FixtureFiles() []string {
	return []string{"signing.json", "messages.json", "eval.json"}
}
