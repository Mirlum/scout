// persistedJSONLState: forma persistida del estado de dedup (H1) SIN el CWD
// en claro (§6.2: "jamás persistido en claro (viaja solo por redact)") — el
// CWD se retiene solo en memoria del daemon entre pasadas.
package aggregate

import (
	"bytes"
	"encoding/json"
	"agentwatch/internal/harness/parse"
)

type persistedJSONLState struct {
	Fuente        string                        `json:"fuente"`
	Usage         map[string]parse.JSONLUsage   `json:"usage"`
	FirstSeenMS   int64                         `json:"first_seen_ms"`
	LastSeenMS    int64                         `json:"last_seen_ms"`
	LastTimestamp string                        `json:"last_timestamp,omitempty"`
	Model         string                        `json:"model,omitempty"`
	Version       string                        `json:"version,omitempty"`
	SessionID     string                        `json:"session_id,omitempty"`
	SpawnedAgents map[string]struct{}           `json:"spawned_agents,omitempty"`
	ToolCalls     int                           `json:"tool_calls"`
}

func fromState(st *parse.JSONLSourceState) persistedJSONLState {
	if st == nil {
		return persistedJSONLState{}
	}
	usage := make(map[string]parse.JSONLUsage, len(st.Usage))
	for k, v := range st.Usage {
		usage[k] = v
	}
	spawned := make(map[string]struct{}, len(st.SpawnedAgents))
	for k := range st.SpawnedAgents {
		spawned[k] = struct{}{}
	}
	return persistedJSONLState{
		Fuente: st.Fuente, Usage: usage,
		FirstSeenMS: st.FirstSeenMS, LastSeenMS: st.LastSeenMS,
		LastTimestamp: st.LastTimestamp, Model: st.Model, Version: st.Version,
		SessionID: st.SessionID, SpawnedAgents: spawned, ToolCalls: st.ToolCalls,
	}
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
		Fuente: p.Fuente, Usage: usage,
		FirstSeenMS: p.FirstSeenMS, LastSeenMS: p.LastSeenMS,
		LastTimestamp: p.LastTimestamp, Model: p.Model, Version: p.Version,
		SessionID: p.SessionID, SpawnedAgents: spawned, ToolCalls: p.ToolCalls,
	}
}

// marshalIndent/unmarshalStrict: serialización determinista y carga estricta
// del estado persistido.
func marshalIndent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// unmarshalStrict decodifica JSON rechazando claves desconocidas (el estado
// es interno: un shape inesperado es corrupción, no un default silencioso).
func unmarshalStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
