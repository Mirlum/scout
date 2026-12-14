// persistedJSONLState: forma persistida LEGADA del estado de dedup (H1)
// SIN el CWD en claro (§6.2: "jamás persistido en claro (viaja solo por
// redact)") — el CWD se retiene solo en memoria del daemon entre pasadas.
// Desde el Encargo re-acotado 5 (§5 v1.5) el almacén es SQLite POR FILAS;
// esta shape queda SOLO para la MIGRACIÓN del parser_state.json legado
// (aggregate.DedupStateStore.Load) — se lee, nunca se escribe.
package aggregate

import (
	"bytes"
	"encoding/json"
	"github.com/duvango/mirlum/internal/harness/parse"
)

type persistedJSONLState struct {
	Fuente        string                      `json:"fuente"`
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
		Fuente: p.Fuente, Usage: usage,
		FirstSeenMS: p.FirstSeenMS, LastSeenMS: p.LastSeenMS,
		LastTimestamp: p.LastTimestamp, Model: p.Model, Version: p.Version,
		SessionID: p.SessionID, SpawnedAgents: spawned, ToolCalls: p.ToolCalls,
	}
}

// unmarshalStrict: carga estricta del estado persistido (el guardado es
// streaming, ver DedupStateStore.Save).
func unmarshalStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
