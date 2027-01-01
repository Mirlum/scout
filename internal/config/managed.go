package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mirlum/scout-contract/contract"
)

// CentralConfig holds the phase-3 central-task opt-in. The allowlist is EMPTY
// by default: no remote task type can execute until the operator enables it
// explicitly in scout.toml.
type CentralConfig struct {
	// Tasks lists the enabled task types, optionally as "type@version".
	// Unknown types, unsupported versions and duplicates are rejected by
	// Validate (D8: strict config, never silent defaults).
	Tasks []string `toml:"tasks"`
}

// ManagedState is written by Scout when it applies config.patch. It lives in
// the same TOML file as the effective configuration so a single atomic rename
// commits the configuration, the revision and the applied task_id together.
// Users must not edit this section by hand.
type ManagedState struct {
	Revision          uint64 `toml:"revision,omitempty"`
	LastAppliedTaskID string `toml:"last_applied_task_id,omitempty"`
	ContentHash       string `toml:"content_hash,omitempty"`
}

// ParseTaskCapability parses one allowlist entry: "type" (resolves to the
// highest catalog version of that type) or "type@version".
func ParseTaskCapability(spec string) (contract.TaskCapability, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return contract.TaskCapability{}, fmt.Errorf("empty task capability")
	}
	typ := spec
	ver := 0
	if i := strings.LastIndex(spec, "@"); i >= 0 {
		typ = strings.TrimSpace(spec[:i])
		v, err := strconv.Atoi(strings.TrimSpace(spec[i+1:]))
		if err != nil || v <= 0 {
			return contract.TaskCapability{}, fmt.Errorf("invalid task version in %q", spec)
		}
		ver = v
	}
	if typ == "" || strings.ContainsAny(typ, " \t\r\n") {
		return contract.TaskCapability{}, fmt.Errorf("invalid task type in %q", spec)
	}
	if ver == 0 {
		// Resolve the highest catalog version for this type.
		for _, c := range contract.Catalog() {
			if c.Type == typ && c.Version > ver {
				ver = c.Version
			}
		}
		if ver == 0 {
			return contract.TaskCapability{}, fmt.Errorf("unknown task type %q (not in the contract catalog)", typ)
		}
	}
	if !contract.CatalogSupports(typ, ver) {
		return contract.TaskCapability{}, fmt.Errorf("task %s@%d is not in the contract catalog", typ, ver)
	}
	return contract.TaskCapability{Type: typ, Version: ver}, nil
}

func validateTaskAllowlist(tasks []string) error {
	seen := make(map[string]bool, len(tasks))
	for _, spec := range tasks {
		c, err := ParseTaskCapability(spec)
		if err != nil {
			return fmt.Errorf("central.tasks: %w", err)
		}
		key := c.Type + "@" + strconv.Itoa(c.Version)
		if seen[key] {
			return fmt.Errorf("central.tasks: duplicate capability %s", key)
		}
		seen[key] = true
	}
	return nil
}

// Capabilities returns the enabled capabilities in deterministic order. The
// config is assumed validated; invalid entries are ignored defensively.
func (c Config) Capabilities() []contract.TaskCapability {
	out := make([]contract.TaskCapability, 0, len(c.Central.Tasks))
	seen := make(map[string]bool, len(c.Central.Tasks))
	for _, spec := range c.Central.Tasks {
		cap, err := ParseTaskCapability(spec)
		if err != nil {
			continue
		}
		key := cap.Type + "@" + strconv.Itoa(cap.Version)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, cap)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].Version < out[j].Version
	})
	return out
}

// contentHash hashes the effective configuration WITHOUT the managed section.
// It uses the same TOML encoding that SaveFile writes, so load(encode(c)) is
// stable and a manual edit is detected as a hash mismatch.
func (c Config) contentHash() string {
	c.Managed = ManagedState{}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return ""
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:])
}

// Revision returns the effective applied revision. If the configuration was
// edited manually after the last managed write (content hash mismatch), the
// effective revision is the stored one plus one and no applied task_id is
// considered current.
func (c Config) Revision() uint64 {
	if c.Managed.ContentHash != "" && c.Managed.ContentHash != c.contentHash() {
		return c.Managed.Revision + 1
	}
	return c.Managed.Revision
}

// AppliedTask reports whether taskID is the last applied task on the current
// (unedited) configuration and returns its resulting revision.
func (c Config) AppliedTask(taskID string) (uint64, bool) {
	if taskID == "" || c.Managed.ContentHash == "" || c.Managed.LastAppliedTaskID != taskID {
		return 0, false
	}
	if c.Managed.ContentHash != c.contentHash() {
		return 0, false
	}
	return c.Managed.Revision, true
}

// WithManaged stamps revision and taskID into the managed section and
// recomputes the content hash of the configuration values.
func (c Config) WithManaged(revision uint64, taskID string) (Config, error) {
	c.Managed = ManagedState{}
	h := c.contentHash()
	if h == "" {
		return c, fmt.Errorf("config: cannot compute content hash")
	}
	c.Managed = ManagedState{Revision: revision, LastAppliedTaskID: taskID, ContentHash: h}
	return c, nil
}

// Encode serializes the full configuration as TOML.
func Encode(c Config) ([]byte, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return nil, fmt.Errorf("config: encoding: %w", err)
	}
	return buf.Bytes(), nil
}

// SaveFile atomically writes the full configuration to path (temp file in the
// same directory + fsync + rename). The file keeps its permissions if it
// already exists, otherwise 0600 is used.
func SaveFile(path string, c Config) error {
	if path == "" {
		return fmt.Errorf("config: empty path")
	}
	b, err := Encode(c)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: creating %s: %w", dir, err)
	}
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".scout.toml.tmp-*")
	if err != nil {
		return fmt.Errorf("config: creating temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("config: chmod temp file: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("config: writing temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("config: fsync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: closing temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("config: replacing %s: %w", path, err)
	}
	cleanup = false
	return nil
}
