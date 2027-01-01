package contract

import (
	"crypto/ed25519"
	"encoding/base64"
)

// KeyRotationRequest is the signed body of POST
// /v1/nodes/{node_id}/key-rotation. The HTTP request itself is signed by the
// old key; the body also carries the rotation payload signed by both the old
// and the new node keys (proof of possession of the new key).
type KeyRotationRequest struct {
	NewKeyID     string `json:"new_key_id"`
	NewPublicKey string `json:"new_public_key"`
	OldSignature string `json:"old_signature"`
	NewSignature string `json:"new_signature"`
	TimestampMS  int64  `json:"timestamp_ms"`
	Nonce        string `json:"nonce"`
}

// SigningString returns the payload both keys sign.
func (r KeyRotationRequest) SigningString(nodeID, oldKeyID string, wireVersion int) string {
	return RotationSigningString(nodeID, oldKeyID, r.NewKeyID, r.NewPublicKey, wireVersion, r.TimestampMS, r.Nonce)
}

// NewKeyRotationRequest builds a fully signed rotation request from the old
// and new private keys.
func NewKeyRotationRequest(oldPriv, newPriv ed25519.PrivateKey, nodeID, oldKeyID string, wireVersion int, timestampMS int64, nonce string) (KeyRotationRequest, error) {
	newPub, ok := newPriv.Public().(ed25519.PublicKey)
	if !ok {
		return KeyRotationRequest{}, invalid(CodeBadRequest, "new_public_key", "private key has no Ed25519 public key")
	}
	r := KeyRotationRequest{
		NewKeyID:     KeyIDFromPublicKey(newPub),
		NewPublicKey: EncodePublicKey(newPub),
		TimestampMS:  timestampMS,
		Nonce:        nonce,
	}
	signing := r.SigningString(nodeID, oldKeyID, wireVersion)
	r.OldSignature = Sign(oldPriv, signing)
	r.NewSignature = Sign(newPriv, signing)
	return r, nil
}

// Validate checks the shape of the rotation request.
func (r KeyRotationRequest) Validate() error {
	if err := checkKeyID("new_key_id", r.NewKeyID); err != nil {
		return err
	}
	pub, err := DecodePublicKey(r.NewPublicKey)
	if err != nil {
		return invalid(CodeBadRequest, "new_public_key", "%v", err)
	}
	if got := KeyIDFromPublicKey(pub); got != r.NewKeyID {
		return invalid(CodeBadRequest, "new_key_id", "does not match new_public_key")
	}
	if !ValidNonce(r.Nonce) {
		return invalid(CodeBadRequest, "nonce", "must be 32 lowercase hex chars")
	}
	if r.TimestampMS <= 0 {
		return invalid(CodeBadRequest, "timestamp_ms", "must be > 0")
	}
	for _, f := range []struct{ name, sig string }{{"old_signature", r.OldSignature}, {"new_signature", r.NewSignature}} {
		raw, err := base64.StdEncoding.DecodeString(f.sig)
		if err != nil || len(raw) != ed25519.SignatureSize {
			return invalid(CodeBadRequest, f.name, "must be a base64 Ed25519 signature")
		}
	}
	return nil
}

// Verify checks both signatures: the old key proves the rotation was
// authorised and the new key proves possession of its private key.
func (r KeyRotationRequest) Verify(oldPub ed25519.PublicKey, nodeID, oldKeyID string, wireVersion int) bool {
	newPub, err := DecodePublicKey(r.NewPublicKey)
	if err != nil || KeyIDFromPublicKey(newPub) != r.NewKeyID {
		return false
	}
	signing := r.SigningString(nodeID, oldKeyID, wireVersion)
	return Verify(oldPub, signing, r.OldSignature) && Verify(newPub, signing, r.NewSignature) && ValidNonce(r.Nonce)
}

// KeyRotationResponse is the signed body of a successful key rotation.
type KeyRotationResponse struct {
	KeyID string `json:"key_id"`
}

// Validate checks the response.
func (r KeyRotationResponse) Validate() error {
	return checkKeyID("key_id", r.KeyID)
}
