// persistedJSONLState is the LEGACY persisted shape of the dedup state (H1)
// WITHOUT the cleartext CWD (§6.2: "never persisted in cleartext (travels
// only through redaction)") — the CWD is retained only in daemon memory
// between passes. Since Task re-scoped 5 (§5 v1.5), the store is SQLite BY
// ROWS; this shape remains ONLY for MIGRATING the legacy parser_state.json
// (aggregate.DedupStateStore.Load) — it is read, never written.
package aggregate

import (
	"bytes"
	"encoding/json"

	"github.com/mirlum/scout/internal/harness/parse"
)

type persistedJSONLState struct {
	Source        string                      `json:"fuente"`
	Usage         map[string]parse.JSONLUsage `json:"usage"`
	FirstSeenMS   int64                       `json:"first_seen_ms"`
	LastSeenMS    int64                       `json:"last_seen_ms"`
	LastTimestamp string                      `json:"last_timestamp,omitempty"`
	Model         string                      `json:"model,omitempty"`
	Version       string                      `json:"version,omitempty"`
	SessionID     string                      `json:"session_id,omitempty"`
	SpawnedAgents map[string]struct{}         `json:"spawned_agents,omitempty"`
	ToolCalls     int                         `json:"tool_calls"`
}

func (p persistedJSONLState) toState() *parse.JSONLSourceState {
	usage := make(map[string]parse.JSONLUsage, len(p.Usage))
	for k, v := range p.Usage {
		usage[k] = v
	}
	spawned := make(map[string]struct{}, len(p.SpawnedAgents))
	for k := range p.SpawnedAgents {
		spawned[k] = struct{}{}
	}
	return &parse.JSONLSourceState{
		Fuente: p.Source, Usage: usage,
		FirstSeenMS: p.FirstSeenMS, LastSeenMS: p.LastSeenMS,
		LastTimestamp: p.LastTimestamp, Model: p.Model, Version: p.Version,
		SessionID: p.SessionID, SpawnedAgents: spawned, ToolCalls: p.ToolCalls,
	}
}

// unmarshalStrict performs a strict load of the persisted state (saving is
// streaming; see DedupStateStore.Save).
func unmarshalStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
