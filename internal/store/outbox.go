// Truncado del payload de sync_outbox (§5/S6a): "payload TEXT — JSON ya
// redactado y TRUNCADO A 8 KB (límite S6a)". La política, con marcador
// EXPLÍCITO de truncado:
//
//  1. payload ≤ 8 KB → tal cual;
//  2. si excede, se re-marsha SIN attrs (el desglose es lo voluminoso); si
//     cabe, con `"attrs_truncated": true` — las métricas de columna (ts,
//     estado, tokens, confidence) sobreviven íntegras;
//  3. si aún no cabe, marcador mínimo `{"__truncated__": true, "bytes": N}`.
//
// El JSON resultante es SIEMPRE válido (la central futura no recibirá
// basura de corte a mitad de objeto).
package store

import (
	"encoding/json"
)

// outboxMarker es el marcador de truncado del payload (S6a).
const outboxMarker = "__truncated__"

// TruncatePayload aplica la política de truncado a 8 KB (S6a). maxBytes es
// el tope (model.AttrsBytesMax en producción; parametrizable para tests).
func TruncatePayload(payload []byte, maxBytes int) string {
	if len(payload) <= maxBytes {
		return string(payload)
	}
	var m map[string]any
	if json.Unmarshal(payload, &m) == nil && m != nil {
		delete(m, "attrs")
		trimmed, err := json.Marshal(m)
		if err == nil && len(trimmed)+40 <= maxBytes {
			m["attrs_truncated"] = true
			m[outboxMarker] = true
			if b2, err2 := json.Marshal(m); err2 == nil && len(b2) <= maxBytes {
				return string(b2)
			}
		}
	}
	minimal, _ := json.Marshal(map[string]any{
		outboxMarker: true,
		"bytes":      len(payload),
	})
	return string(minimal)
}
