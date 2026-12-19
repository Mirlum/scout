package redact

// Marker for rotation of the local hash key (R8, §10.2): after a conscious
// rotation of hash.key, subsequent samples carry hash_key_rotated: true in
// attrs so that the future central service does NOT correlate series with
// different keys. Doctor detects the mismatch with meta.hash_key_id
// (fingerprint).

// AttrHashKeyRotated is the marker key in sample attrs (R8).
const AttrHashKeyRotated = "hash_key_rotated"

// MarkHashKeyRotated adds the rotation marker to attrs (R8).
func MarkHashKeyRotated(attrs map[string]any) map[string]any {
	if attrs == nil {
		attrs = make(map[string]any, 1)
	}
	attrs[AttrHashKeyRotated] = true
	return attrs
}

// HashKeyRotated reads the rotation marker from attrs (R8).
func HashKeyRotated(attrs map[string]any) bool {
	v, ok := attrs[AttrHashKeyRotated]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}
