// Package definitions implements definition discovery (spec «descubrimiento
// de definiciones» v0.1, adopted v1.18 — Camino 1): it finds the DECLARATIVE
// definitions of agents/skills that exist on the host (whether or not they are
// installed in a harness, and whether or not they have been executed),
// extracts only their METADATA + a local fingerprint, and relates them to the
// observed sessions.
//
// Privacy/safety rules materialized here (the design's GATE, §9.2/§5.2):
//
//   - The file content is UNTRUSTED DATA: it is analyzed, NEVER executed, and
//     its references/includes are NEVER followed (RN-02: discovery only reads).
//   - Only the frontmatter is read, up to a byte cap; the body is NEVER
//     stored (RN-03). A binary file, a malformed header, or an oversized file
//     NEVER breaks the analysis: they are classified candidate/unreadable/
//     too_large (RN-06 honesty).
//   - The fingerprint is a LOCAL HMAC (hash.key): the content is never stored,
//     only its fingerprint, and it is not comparable across machines (P7).
package definitions

import (
	"strings"
)

// ReadStatus classifies how a definition file was read (the
// definition_occurrences.read_status column, spec §5.2).
type ReadStatus string

const (
	ReadOK         ReadStatus = "ok"         // valid frontmatter, metadata extracted
	ReadUnreadable ReadStatus = "unreadable" // binary or I/O error (permissions, corrupt)
	ReadCandidate  ReadStatus = "candidate"  // looks like a definition but malformed → the user confirms (RN-06)
	ReadTooLarge   ReadStatus = "too_large"  // the frontmatter exceeded the byte cap
)

// Safety caps (spec §5.2 / RNF-D.02): the frontmatter is read up to
// MaxFrontmatterBytes; a definition file is small, so anything above
// MaxFileBytes is too_large (memory NEVER grows with the file/tree).
const (
	MaxFrontmatterBytes = 8192    // 8 KB of frontmatter is generous for name/description/mode/model
	MaxFileBytes        = 1 << 20 // 1 MB: a definition file larger than this is not a definition
	MaxTreeFiles        = 512     // a skill folder with more files than this is truncated (pathological tree)
	MaxTreeDepth        = 12      // and deeper than this is not followed
)

// ParseFrontmatter extracts the FLAT YAML frontmatter ("key: value" pairs
// between --- markers) of a definition file. SAFE by design (spec §5.2): it
// reads only up to MaxFrontmatterBytes, parses only flat pairs (NO nesting, NO
// execution, NO following references), and classifies binary/malformed/oversized
// content as unreadable/candidate/too_large WITHOUT failing. The content is
// UNTRUSTED DATA. It returns the extracted fields and the read status.
func ParseFrontmatter(data []byte) (map[string]string, ReadStatus) {
	if isBinary(data) {
		return nil, ReadUnreadable
	}
	search := data
	capped := false
	if len(search) > MaxFrontmatterBytes {
		search = search[:MaxFrontmatterBytes]
		capped = true
	}
	// Normalize CRLF/CR → LF (a definition file may use any ending).
	s := strings.ReplaceAll(string(search), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	// The frontmatter MUST open with --- on the first line.
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, ReadCandidate
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "---" || t == "..." {
			end = i
			break
		}
	}
	if end < 0 {
		if capped {
			return nil, ReadTooLarge // did not close within the cap
		}
		return nil, ReadCandidate // closed never: malformed
	}
	fields := make(map[string]string, end)
	for _, raw := range lines[1:end] {
		// An INDENTED line is NESTED content: skipped (flat parsing only — no
		// YAML structure, so no pathological tree to defend against).
		if raw == "" || raw[0] == ' ' || raw[0] == '\t' {
			continue
		}
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue // blank or comment
		}
		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue // not a flat "key: value" pair: skipped
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		v = strings.Trim(v, `"'`) // strip surrounding quotes
		// An EMPTY value (e.g. "tools:" introducing a map) is not scalar
		// metadata: skipped. The fields that matter (name/description/model/
		// mode) always carry a value.
		if k == "" || v == "" {
			continue
		}
		fields[k] = v
	}
	if len(fields) == 0 {
		return nil, ReadCandidate // a header without fields is not a valid definition
	}
	return fields, ReadOK
}

// isBinary detects content that is NOT text (a NUL byte, or a high ratio of
// non-printable bytes in the head): such a file named like a definition is
// classified unreadable, never parsed (spec §5.2 hostile-files case).
func isBinary(data []byte) bool {
	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	if len(head) == 0 {
		return false
	}
	nonPrintable := 0
	for _, b := range head {
		if b == 0 {
			return true // a NUL byte is definitive
		}
		// printable ASCII + the common text bytes (tab, LF, CR) + UTF-8 lead/continuation.
		if b < 0x09 || (b > 0x0d && b < 0x20) || b == 0x7f {
			nonPrintable++
		}
	}
	// More than 30% non-printable → binary (tolerant of UTF-8 multibyte).
	return nonPrintable*100/len(head) > 30
}
