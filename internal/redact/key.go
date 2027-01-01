package redact

// The local hash key (§6.2, ADR-0009): 32 bytes generated with crypto/rand
// on first startup; stored in <datadir>/hash.key with user-only permissions
// (0600 on POSIX; a restrictive ACL on Windows). The key NEVER leaves the
// host: it is not in the buffer, logs, sync_outbox, or buffer backups (R8).
// meta.hash_key_id contains ONLY the key's SHA-256 fingerprint.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// KeyBytes: the local key is 32 bytes (§6.2).
const KeyBytes = 32

// hashTruncateBytes: truncation of derived hashes (§6.2): project_hash =
// HMAC-SHA256 truncated to "16-byte hex" (32 hex characters); hash_key_id =
// the key's SHA-256 fingerprint, truncated identically.
const hashTruncateBytes = 16

// ErrNoKey: the key does not exist yet (not a fatal error: the caller decides
// whether this is the first startup and it should generate the key with LoadOrCreate).
var ErrNoKey = errors.New("redact: hash.key does not exist yet (first startup)")

// ProtectPrivateFile applies the same user-only protection used for hash.key
// (0600 on POSIX, protected SYSTEM+current-user DACL on Windows) to a private
// file of Scout (for example the central node key or the enrollment state).
func ProtectPrivateFile(path string) error { return protectKeyFile(path) }

// Key is the local hash key in memory. bytes is not serialized to any
// external format except hash.key on first startup.
type Key struct {
	path  string
	bytes []byte
}

// LoadOrCreate loads the key from path or generates it with crypto/rand on
// first use (§6.2), with user-only permissions. Idempotent: if the key
// already exists, it is returned unchanged (it is not silently rotated, R8).
func LoadOrCreate(path string) (*Key, error) {
	k, err := Load(path)
	if err == nil {
		return k, nil
	}
	if !errors.Is(err, ErrNoKey) {
		return nil, err
	}
	raw := make([]byte, KeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("redact: generating local key (crypto/rand): %w", err)
	}
	// Ensure the key's parent directory exists before creating the file. The
	// cold path (`scout status` without a buffer) reaches LoadOrCreate before
	// anything else created the datadir, and OpenFile on a missing directory
	// fails with "the system cannot find the path specified". MkdirAll is
	// idempotent — the daemon path already Ensures the datadir, so this is a
	// no-op there (same 0700 as paths.Ensure).
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("redact: creating the key directory %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("redact: creating %s: %w", path, err)
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return nil, fmt.Errorf("redact: writing %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, fmt.Errorf("redact: sync of %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("redact: closing %s: %w", path, err)
	}
	if err := protectKeyFile(path); err != nil {
		return nil, fmt.Errorf("redact: restricting permissions on %s: %w", path, err)
	}
	return &Key{path: path, bytes: raw}, nil
}

// Load loads the existing key. It returns ErrNoKey if the file does not exist
// and a clear error if its length differs from the design (32 bytes, §6.2).
func Load(path string) (*Key, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoKey
		}
		return nil, fmt.Errorf("redact: reading %s: %w", path, err)
	}
	if len(raw) != KeyBytes {
		return nil, fmt.Errorf("redact: %s has %d bytes, want %d — corrupt local key (R8: existing project_hash values stop correlating)", path, len(raw), KeyBytes)
	}
	return &Key{path: path, bytes: raw}, nil
}

// Path returns the key file path.
func (k *Key) Path() string { return k.path }

// Fingerprint returns hash_key_id (§6.2, R8): the key's SHA-256 fingerprint,
// truncated (16-byte hex). It goes ONLY in meta.hash_key_id: never the key.
func (k *Key) Fingerprint() string {
	sum := sha256.Sum256(k.bytes)
	return hex.EncodeToString(sum[:hashTruncateBytes])
}

// HMAC is the local hash primitive (§6.2 layer 3): HMAC-SHA256(value,
// local_key) truncated to 16 bytes of hex (32 hex characters). Same value +
// same key → same hash; NOT comparable across machines (the key never leaves
// the host, ADR-0009/P7 — intentional for privacy). It backs project_hash
// (HMACProject) and, v1.18, the definition fingerprints (change/move
// detection without ever storing or comparing cleartext content).
func (k *Key) HMAC(value string) string {
	mac := hmac.New(sha256.New, k.bytes)
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil)[:hashTruncateBytes])
}

// HMACProject calculates project_hash (§6.2): HMAC-SHA256(value, local_key)
// truncated (16-byte hex = 32 hex characters). Local correlation:
// same project → same hash; external irreversibility: the key never leaves
// the host (ADR-0009).
func (k *Key) HMACProject(value string) string {
	return k.HMAC(value)
}
