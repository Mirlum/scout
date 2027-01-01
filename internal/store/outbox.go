// sync_outbox payload truncation (§5/S6a): "payload TEXT — JSON already
// redacted and TRUNCATED TO 8 KB (S6a limit)". The policy uses an EXPLICIT
// truncation marker:
//
//  1. payload ≤ 8 KB → verbatim;
//  2. if it exceeds the limit, re-marshal WITHOUT attrs (the breakdown is
//     the bulky part); if it fits, add ONLY `"attrs_truncated": true` (no
//     __truncated__, no bytes) — column metrics (ts, state, tokens,
//     confidence) survive intact;
//  3. if it still does not fit, use the minimal marker
//     `{"__truncated__": true, "bytes": N}`.
//
// These are exactly the three payload shapes accepted by the wire contract
// (scout-contract ValidateSamplePayload); mixing the markers is rejected as
// malformed_item. Phase 2 migration normalizes legacy rows that used to carry
// both attrs_truncated and __truncated__.
//
// The resulting JSON is ALWAYS valid (the future central service will never
// receive a cut-off fragment of an object).
package store

import (
	"encoding/json"
)

// outboxMarker is the payload truncation marker (S6a).
const outboxMarker = "__truncated__"

// TruncatePayload applies the 8 KB truncation policy (S6a). maxBytes is the
// limit (model.AttrsBytesMax in production; configurable for tests).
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
