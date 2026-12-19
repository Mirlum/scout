// Package redact applies the redaction policy (§6.2): a closed allowlist
// declared in the manifest, local HMAC-SHA256 hashing with the key from
// <datadir>/hash.key for project paths/slugs, and a pattern redactor
// (second barrier, R4-like). Content ends here and never proceeds. Safe
// parse errors (D1: offset/hash, never the raw line) and a key-rotation
// marker (R8: hash_key_rotated).
package redact
