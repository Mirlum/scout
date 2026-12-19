// Package winpath provides path normalization for USE AS A KEY (Assignment 7,
// §5 I5). A Windows path may arrive in variants that the FS considers
// THE SAME but that, when hashed raw, produce DIFFERENT keys:
//
//   - separators: `C:\a\b` vs `C:/a/b` (backslash vs forward slash);
//   - letter case: `C:\Users\Casa` vs `c:\users\casa` (FS is case-insensitive);
//   - short 8.3 forms: `RUNNER~1` vs the actual long name.
//
// Normalize canonicalizes BEFORE hashing: two variants of the same path
// produce the SAME key (cursors.fuente C4 — the upsert never creates separate
// rows due to the path's form). Normalization is READ-ONLY: 8.3 expansion
// queries the FS (GetLongPathName) but never writes.
//
// Documented scope (DESIGN §6.2 v1.7): it applies to path-derived KEYS;
// hashed VALUES (cwd/directory → project_hash) preserve the value supplied by
// the source (normalizing them would change all historical project_hash values
// in bulk for a variation that the v1 identity can no longer produce: two
// rows for the same agent).
package winpath

// Normalize returns the canonical form of p for use as a hashable key.
// Empty → empty. It never fails: if 8.3 expansion is unavailable, the
// normalized input remains stable (ToSlash + case folding on Windows; only
// ToSlash on POSIX, where the FS IS case-sensitive).
func Normalize(p string) string {
	return normalize(p)
}
