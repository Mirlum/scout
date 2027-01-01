// Package central implements the node side of the Scout ↔ central wire
// contract: local node identity, persisted enrollment state, the signed
// client (enrollment and heartbeat) and a loopback simulator for development.
//
// Node identity lives in <datadir>/central/, outside buffer.db: deleting or
// recreating buffer.db keeps the node, while purging the datadir removes the
// key and a later enrollment creates a new node. The private key never leaves
// the machine and is never logged or sent.
package central

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/redact"
)

const (
	// DirName is the directory under the Scout datadir holding central state.
	DirName = "central"
	// identityFile holds the 32-byte Ed25519 seed (0600).
	identityFile = "node.key"
	// stateFile holds the enrollment state (0600).
	stateFile = "central.json"
)

// Identity is the node's Ed25519 keypair. The private key never leaves the
// node; KeyID is its public fingerprint (SHA-256 of the public key).
type Identity struct {
	PrivateKey ed25519.PrivateKey
	PublicKey  ed25519.PublicKey
	KeyID      string
}

// NewIdentity generates a fresh Ed25519 identity.
func NewIdentity() (Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Identity{}, fmt.Errorf("central: generating node key: %w", err)
	}
	return Identity{PrivateKey: priv, PublicKey: pub, KeyID: contract.KeyIDFromPublicKey(pub)}, nil
}

// SeedHex returns the hex-encoded private seed. Callers must never log it.
func (id Identity) SeedHex() string { return hex.EncodeToString(id.PrivateKey.Seed()) }

// IdentityPath returns the path of the node key file inside dir.
func IdentityPath(dir string) string { return filepath.Join(dir, identityFile) }

// LoadIdentity reads the node key from dir.
func LoadIdentity(dir string) (Identity, error) {
	b, err := os.ReadFile(IdentityPath(dir))
	if err != nil {
		return Identity{}, err
	}
	if len(b) != ed25519.SeedSize {
		return Identity{}, fmt.Errorf("central: %s is not an Ed25519 seed", IdentityPath(dir))
	}
	priv := ed25519.NewKeyFromSeed(b)
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return Identity{}, errors.New("central: invalid node key")
	}
	return Identity{PrivateKey: priv, PublicKey: pub, KeyID: contract.KeyIDFromPublicKey(pub)}, nil
}

// LoadOrCreateIdentity loads the node key from dir, creating it if absent.
// It reports whether a new key was generated. An existing key is never
// overwritten or rotated implicitly.
func LoadOrCreateIdentity(dir string) (Identity, bool, error) {
	if id, err := LoadIdentity(dir); err == nil {
		return id, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return Identity{}, false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Identity{}, false, fmt.Errorf("central: creating %s: %w", dir, err)
	}
	id, err := NewIdentity()
	if err != nil {
		return Identity{}, false, err
	}
	if err := writeFileAtomic(IdentityPath(dir), id.PrivateKey.Seed(), 0o600); err != nil {
		return Identity{}, false, fmt.Errorf("central: writing node key: %w", err)
	}
	return id, true, nil
}

// writeFileAtomic creates/replaces path with mode 0600 via temp file + rename.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	cleanup = false
	if mode == 0o600 {
		if err := redact.ProtectPrivateFile(path); err != nil {
			return fmt.Errorf("central: protecting %s: %w", path, err)
		}
	}
	return nil
}
