package definitions

// Fingerprints (spec §6.2): a LOCAL HMAC-SHA256 (hash.key) over the normalized
// content — the content is NEVER stored, only its fingerprint, and it is NOT
// comparable across machines (the key never leaves the host, privacy/P7). The
// fingerprint is what enables change/move detection (same fingerprint, new path
// = MOVED, spec 6.1) without ever reading the body again on the next cycle.

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mirlum/scout/internal/redact"
)

// ErrTooLarge: the file exceeds MaxFileBytes (the caller marks it too_large;
// the content is NEVER fully read — RNF-D.02: memory does not grow with the tree).
var ErrTooLarge = fmt.Errorf("definitions: file exceeds MaxFileBytes")

// Normalize normalizes line endings (CRLF/CR → LF) so a pure re-ending does
// not look like a change (spec §6.2). The content is UNTRUSTED DATA.
func Normalize(data []byte) string {
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// FingerprintData is the local fingerprint of already-read content: the HMAC
// (hash.key) over the normalized data. The content is never stored — only the
// fingerprint (spec §6.2). Exposed so a scanner that read the file once can
// fingerprint it without reading it twice.
func FingerprintData(key *redact.Key, data []byte) string {
	return key.HMAC(Normalize(data))
}

// FileFingerprint computes the local fingerprint of a file: it reads up to
// MaxFileBytes, normalizes line endings and HMACs with the local key. The
// content is never returned nor stored. A file larger than MaxFileBytes →
// ErrTooLarge (it is not a definition). An I/O error (permissions, corrupt) is
// returned as-is (the caller marks it unreadable with its reason; it NEVER
// stops the scan).
func FileFingerprint(key *redact.Key, path string) (string, error) {
	if key == nil {
		return "", fmt.Errorf("definitions: a local key is required for the fingerprint (§6.2)")
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if st.Size() > MaxFileBytes {
		return "", ErrTooLarge
	}
	// Read with a hard cap (a file that grows between Stat and Read).
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > MaxFileBytes {
		return "", ErrTooLarge
	}
	return FingerprintData(key, data), nil
}

// FolderFingerprint computes the fingerprint of a skill FOLDER (spec §6.2): the
// ordered tree of (relative path, file fingerprint), HMAC'd as a whole. Caps:
// MaxTreeFiles files and MaxTreeDepth depth (a pathological tree NEVER grows
// memory — RNF-D.02). Symlinks are NOT followed outside the root (a cycle is
// detected and stopped); the content is never stored. Returns the fingerprint
// or an error (unreadable/too_large — the caller classifies it).
func FolderFingerprint(key *redact.Key, dir string) (string, error) {
	if key == nil {
		return "", fmt.Errorf("definitions: a local key is required for the fingerprint (§6.2)")
	}
	type entry struct{ rel, fp string }
	var entries []entry
	count := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable sub-entry does NOT stop the tree: it is recorded as
			// unreadable (RN-06) and the scan continues.
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			entries = append(entries, entry{rel: relTo(dir, p), fp: "unreadable"})
			return nil
		}
		// Depth cap: do not follow deeper directories.
		depth := depthOf(dir, p)
		if d.IsDir() {
			if depth > MaxTreeDepth {
				return fs.SkipDir
			}
			return nil
		}
		// Symlinks are NOT followed outside the root (a cycle is a SkipDir/error).
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // a symlinked file is skipped (not part of the tree's content)
		}
		if count >= MaxTreeFiles {
			return fs.SkipAll // the tree is truncated (pathological): bounded memory
		}
		count++
		fp, ferr := FileFingerprint(key, p)
		if ferr != nil {
			if ferr == ErrTooLarge {
				fp = "too_large"
			} else {
				fp = "unreadable"
			}
		}
		entries = append(entries, entry{rel: relTo(dir, p), fp: fp})
		return nil
	})
	if err != nil {
		return "", err
	}
	// Deterministic order: by relative path (forward slashes, O1).
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.rel)
		b.WriteByte(':')
		b.WriteString(e.fp)
		b.WriteByte('\n')
	}
	return key.HMAC(b.String()), nil
}

func relTo(root, p string) string {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(r)
}

func depthOf(root, p string) int {
	rel := relTo(root, p)
	if rel == "." {
		return 0
	}
	return strings.Count(rel, "/") + 1
}
