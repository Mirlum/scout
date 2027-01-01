package contract

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Signing domains. Each canonical string starts with its domain so a
// signature for one purpose can never be replayed as another.
const (
	DomainRequest  = "scout-req-v1"
	DomainEnroll   = "scout-enroll-v1"
	DomainResponse = "scout-resp-v1"
	DomainTask     = "scout-task-v1"
	DomainRotate   = "scout-rotate-v1"
)

// NewNonce returns a fresh 128-bit nonce as 32 lowercase hex characters.
func NewNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// NewInstanceID returns a fresh 128-bit instance id as 32 lowercase hex chars.
func NewInstanceID() (string, error) {
	return NewNonce()
}

// KeyIDFromPublicKey returns the key_id of an Ed25519 public key: the
// lowercase hex SHA-256 of its 32 raw bytes.
func KeyIDFromPublicKey(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}

// EncodePublicKey encodes a public key as standard base64.
func EncodePublicKey(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

// DecodePublicKey decodes and validates a standard-base64 Ed25519 public key.
func DecodePublicKey(s string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("public key: invalid base64")
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key: expected %d bytes, got %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// Sign returns the standard-base64 Ed25519 signature of message.
func Sign(priv ed25519.PrivateKey, message string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(message)))
}

// Verify reports whether sigB64 is a valid signature of message under pub.
func Verify(pub ed25519.PublicKey, message, sigB64 string) bool {
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, []byte(message), sig)
}

// RequestSignInput is the canonical input of a signed node request.
type RequestSignInput struct {
	Method      string
	Path        string
	WireVersion int
	NodeID      string
	InstanceID  string
	KeyID       string
	TimestampMS int64
	Nonce       string
	Body        []byte
}

// RequestSigningString builds the exact byte string signed for a request:
//
//	scout-req-v1
//	<METHOD>
//	<path>
//	<wire_version>
//	<node_id>
//	<instance_id>
//	<key_id>
//	<timestamp_ms>
//	<nonce>
//	<sha256_hex(body)>
func RequestSigningString(in RequestSignInput) string {
	return strings.Join([]string{
		DomainRequest,
		strings.ToUpper(in.Method),
		in.Path,
		strconv.Itoa(in.WireVersion),
		in.NodeID,
		in.InstanceID,
		in.KeyID,
		strconv.FormatInt(in.TimestampMS, 10),
		in.Nonce,
		sha256Hex(in.Body),
	}, "\n")
}

// EnrollSignInput is the canonical input of an enrollment request.
type EnrollSignInput struct {
	Token       string
	WireVersion int
	InstanceID  string
	KeyID       string
	TimestampMS int64
	Nonce       string
	Body        []byte
}

// EnrollSigningString builds the exact byte string signed for enrollment. The
// token itself is not part of the signed string: only its SHA-256, so the
// token never appears in signature inputs or logs.
func EnrollSigningString(in EnrollSignInput) string {
	return strings.Join([]string{
		DomainEnroll,
		sha256Hex([]byte(in.Token)),
		strconv.Itoa(in.WireVersion),
		in.InstanceID,
		in.KeyID,
		strconv.FormatInt(in.TimestampMS, 10),
		in.Nonce,
		sha256Hex(in.Body),
	}, "\n")
}

// ResponseSignInput is the canonical input of a signed central response.
type ResponseSignInput struct {
	Status       int
	RequestNonce string
	KeyID        string
	TimestampMS  int64
	Body         []byte
}

// ResponseSigningString builds the exact byte string signed by the central
// on every response, binding it to the request nonce.
func ResponseSigningString(in ResponseSignInput) string {
	return strings.Join([]string{
		DomainResponse,
		strconv.Itoa(in.Status),
		in.RequestNonce,
		in.KeyID,
		strconv.FormatInt(in.TimestampMS, 10),
		sha256Hex(in.Body),
	}, "\n")
}

// TaskSignInput is the canonical input of a task signed by the central.
type TaskSignInput struct {
	TaskID       string
	Type         string
	Version      int
	IssuedAtMS   int64
	ExpiresAtMS  int64
	CentralKeyID string
	Args         []byte
}

// TaskSigningString builds the exact byte string the central signs to seal a
// task. Args are hashed in compact JSON form (insignificant whitespace
// removed), so re-indenting the JSON does not change the signature.
func TaskSigningString(in TaskSignInput) string {
	return strings.Join([]string{
		DomainTask,
		in.TaskID,
		in.Type,
		strconv.Itoa(in.Version),
		strconv.FormatInt(in.IssuedAtMS, 10),
		strconv.FormatInt(in.ExpiresAtMS, 10),
		in.CentralKeyID,
		sha256Hex(compactJSON(in.Args)),
	}, "\n")
}

// compactJSON removes insignificant whitespace from a JSON value. If the
// input is not valid JSON it is returned unchanged (validation reports the
// error separately).
func compactJSON(b []byte) []byte {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return b
	}
	return buf.Bytes()
}

// RotationSigningString builds the dual-signature payload for node key
// rotation. Both the old and the new node key sign it.
func RotationSigningString(nodeID, oldKeyID, newKeyID, newPublicKey string, wireVersion int, timestampMS int64, nonce string) string {
	return strings.Join([]string{
		DomainRotate,
		nodeID,
		oldKeyID,
		newKeyID,
		newPublicKey,
		strconv.Itoa(wireVersion),
		strconv.FormatInt(timestampMS, 10),
		nonce,
	}, "\n")
}

// WithinSignatureWindow reports whether tsMS is within ±SignatureWindowMS of
// nowMS.
func WithinSignatureWindow(tsMS, nowMS int64) bool {
	d := nowMS - tsMS
	if d < 0 {
		d = -d
	}
	return d <= SignatureWindowMS
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
