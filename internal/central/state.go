package central

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mirlum/scout-contract/contract"
)

// State is the persisted enrollment of this node with a central service.
// It never holds the private key (kept in node.key) nor enrollment tokens.
type State struct {
	CentralURL          string                `json:"central_url"`
	NodeID              string                `json:"node_id"`
	TenantID            string                `json:"tenant_id"`
	GroupID             string                `json:"group_id"`
	WireVersion         int                   `json:"wire_version"`
	CentralKeys         []contract.CentralKey `json:"central_keys"`
	Limits              contract.Limits       `json:"limits"`
	HeartbeatIntervalMS int64                 `json:"heartbeat_interval_ms"`
	DedupeWindowMS      int64                 `json:"dedupe_window_ms"`
	MinScoutVersion     string                `json:"min_scout_version"`
	EnrolledAtMS        int64                 `json:"enrolled_at_ms"`
}

// StatePath returns the path of the enrollment state inside dir.
func StatePath(dir string) string { return filepath.Join(dir, stateFile) }

// Validate checks the persisted state.
func (s State) Validate() error {
	return contract.EnrollResponse{
		NodeID:              s.NodeID,
		TenantID:            s.TenantID,
		GroupID:             s.GroupID,
		WireVersion:         s.WireVersion,
		CentralKeys:         s.CentralKeys,
		Limits:              s.Limits,
		HeartbeatIntervalMS: s.HeartbeatIntervalMS,
		DedupeWindowMS:      s.DedupeWindowMS,
		MinScoutVersion:     s.MinScoutVersion,
		ServerTimeMS:        s.EnrolledAtMS,
	}.Validate()
}

// LoadState reads the enrollment state from dir. It returns os.ErrNotExist
// (wrapped) when the node is not enrolled.
func LoadState(dir string) (State, error) {
	b, err := os.ReadFile(StatePath(dir))
	if err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, fmt.Errorf("central: %s is not valid enrollment state: %w", StatePath(dir), err)
	}
	if err := s.Validate(); err != nil {
		return State{}, fmt.Errorf("central: %s is not valid enrollment state: %w", StatePath(dir), err)
	}
	return s, nil
}

// SaveState atomically persists the enrollment state with 0600 permissions.
func SaveState(dir string, s State) error {
	if err := s.Validate(); err != nil {
		return fmt.Errorf("central: refusing to save invalid state: %w", err)
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(StatePath(dir), append(b, '\n'), 0o600)
}

// IsNotEnrolled reports whether err means the node has no stored state.
func IsNotEnrolled(err error) bool { return errors.Is(err, os.ErrNotExist) }
