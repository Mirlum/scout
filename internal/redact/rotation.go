package redact

// Marcador de rotación de la clave de hash local (R8, §10.2): ante una
// rotación consciente de hash.key, las samples siguientes llevan en attrs
// hash_key_rotated: true para que la central futura NO cruce series de claves
// distintas. Doctor detecta el mismatch con meta.hash_key_id (huella).

// AttrHashKeyRotated es la clave del marcador en attrs de samples (R8).
const AttrHashKeyRotated = "hash_key_rotated"

// MarkHashKeyRotated añade el marcador de rotación a attrs (R8).
func MarkHashKeyRotated(attrs map[string]any) map[string]any {
	if attrs == nil {
		attrs = make(map[string]any, 1)
	}
	attrs[AttrHashKeyRotated] = true
	return attrs
}

// HashKeyRotated lee el marcador de rotación de attrs (R8).
func HashKeyRotated(attrs map[string]any) bool {
	v, ok := attrs[AttrHashKeyRotated]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}
