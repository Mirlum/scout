package parse

// Antigravity session metadata (§2.4, capture 2026-12-30): the JSONL
// transcript carries only step metrics; the real session TITLE / WORKSPACE
// live in the app-level summary protobuf and the MODEL lives in the per-
// conversation SQLite metadata blob:
//
//   - `<root>/agyhub_summaries_proto.pb` (both roots: desktop and IDE):
//     repeated field 1 -> entry { field 1: conversation id (uuid), field 2:
//     summary { field 1: title, field 9: workspace { repeated field 1:
//     file:// URIs } } }. The title is USER/CONTENT-derived text: it is
//     returned ONLY as LOCAL-ONLY metadata (never enters sample/attrs) and
//     the daemon redacts patterns before persisting it to agent_locations.
//   - `<root>/conversations/<uuid>.db` (only some conversations; the rest
//     are opaque `.pb` blobs): table `gen_metadata` rows (`idx`, `data`
//     BLOB) where the blob's top-level field 1 carries nested field 19
//     (model slug) and field 21 (model display name). Rows are read in
//     REVERSE idx order: the newest non-empty slug wins; if every row has
//     an empty slug, the newest display name is used. Conversations without
//     a `.db` stay UNKNOWN ("" — never invented).
//
// Both sources are OPTIONAL and READ-ONLY: a missing/unreadable file yields
// empty metadata (the transcript sample is still valid). Nothing here is
// allowed to fail the scan, and no error message carries source content.

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// maxBrainMetadataBytes bounds the summaries protobuf read (the real file is
// ~15 KB; an unexpectedly huge file is not loaded into memory).
const maxBrainMetadataBytes = 8 << 20

// maxBrainMetadataRows bounds the gen_metadata rows inspected per session.
const maxBrainMetadataRows = 4096

// pbField is one decoded protobuf wire field (only length-delimited payloads
// are needed; varints/fixed fields are skipped during decode).
type pbField struct {
	num  int
	data []byte
}

// readPBVarint decodes a base-128 unsigned varint, returning the value and
// the number of bytes consumed (0 = malformed/truncated).
func readPBVarint(b []byte) (uint64, int) {
	var x uint64
	var s uint
	for i, c := range b {
		if c < 0x80 {
			return x | uint64(c)<<s, i + 1
		}
		if i >= 9 {
			return 0, 0
		}
		x |= uint64(c&0x7f) << s
		s += 7
	}
	return 0, 0
}

// pbFields decodes the top-level fields of one protobuf message. It is
// deliberately tolerant: on malformed/truncated input it returns what was
// decoded so far (never panics, never loops).
func pbFields(b []byte) []pbField {
	var out []pbField
	i := 0
	for i < len(b) {
		tag, n := readPBVarint(b[i:])
		if n <= 0 {
			return out
		}
		i += n
		num, wire := int(tag>>3), int(tag&7)
		if num <= 0 {
			return out
		}
		switch wire {
		case 0: // varint
			_, m := readPBVarint(b[i:])
			if m <= 0 {
				return out
			}
			i += m
		case 1: // fixed64
			if i+8 > len(b) {
				return out
			}
			i += 8
		case 2: // length-delimited
			l, m := readPBVarint(b[i:])
			if m <= 0 {
				return out
			}
			i += m
			if l > uint64(len(b)-i) {
				return out
			}
			end := i + int(l)
			out = append(out, pbField{num: num, data: b[i:end]})
			i = end
		case 5: // fixed32
			if i+4 > len(b) {
				return out
			}
			i += 4
		default: // groups/unsupported: stop (tolerant)
			return out
		}
	}
	return out
}

// pbFirstBytes returns the payload of the first length-delimited field with
// the given number (nil if absent or not length-delimited).
func pbFirstBytes(fields []pbField, num int) []byte {
	for _, f := range fields {
		if f.num == num {
			return f.data
		}
	}
	return nil
}

// brainSummary is the per-conversation metadata decoded from the summaries
// protobuf: the raw title and the first workspace URI.
type brainSummary struct {
	Title        string
	WorkspaceURI string
}

// readBrainSummaries decodes `<root>/<metadata.summaries>` (best effort).
// Missing/unreadable/malformed → empty map (honest UNKNOWN).
func (s *JSONLBrainScan) readBrainSummaries(root string) map[string]brainSummary {
	rel := strings.TrimSpace(s.params.Metadata.Summaries)
	if rel == "" {
		return nil
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	st, err := os.Stat(p)
	if err != nil || st.IsDir() || st.Size() <= 0 || st.Size() > maxBrainMetadataBytes {
		return nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	out := map[string]brainSummary{}
	for _, entry := range pbFields(data) {
		if entry.num != 1 {
			continue
		}
		ef := pbFields(entry.data)
		id := strings.TrimSpace(string(pbFirstBytes(ef, 1)))
		if id == "" {
			continue
		}
		summary := pbFields(pbFirstBytes(ef, 2))
		title := strings.TrimSpace(string(pbFirstBytes(summary, 1)))
		ws := pbFields(pbFirstBytes(summary, 9))
		uri := ""
		for _, f := range ws {
			if f.num == 1 {
				if u := strings.TrimSpace(string(f.data)); u != "" {
					uri = u
					break
				}
			}
		}
		out[id] = brainSummary{Title: title, WorkspaceURI: uri}
	}
	return out
}

// fileURIToPath converts a `file://` URI to a local path: percent-decoded,
// forward slashes, and on Windows the leading slash before the drive letter
// is dropped (`file:///c:/work/x` → `C:/work/x`). Non-file URIs → "".
func fileURIToPath(uri string) string {
	uri = strings.TrimSpace(uri)
	if len(uri) < len("file://") || !strings.EqualFold(uri[:len("file://")], "file://") {
		return ""
	}
	rest := uri[len("file://"):]
	if dec, err := url.PathUnescape(rest); err == nil {
		rest = dec
	}
	if rest == "" {
		return ""
	}
	// Windows drive form: /C:/... -> C:/...
	if len(rest) >= 3 && rest[0] == '/' && rest[2] == ':' &&
		((rest[1] >= 'a' && rest[1] <= 'z') || (rest[1] >= 'A' && rest[1] <= 'Z')) {
		drive := rest[1]
		if drive >= 'a' && drive <= 'z' {
			drive -= 'a' - 'A'
		}
		return string(drive) + rest[2:]
	}
	return rest
}

// antigravityModelFromBlob decodes one gen_metadata.data protobuf blob:
// top-level field 1 → nested field 19 (model slug) and field 21 (display
// name). Both may be empty in a row.
func antigravityModelFromBlob(data []byte) (slug, display string) {
	for _, f := range pbFields(data) {
		if f.num != 1 {
			continue
		}
		nested := pbFields(f.data)
		if slug == "" {
			slug = strings.TrimSpace(string(pbFirstBytes(nested, 19)))
		}
		if display == "" {
			display = strings.TrimSpace(string(pbFirstBytes(nested, 21)))
		}
		if slug != "" {
			return slug, display
		}
	}
	return slug, display
}

// readConversationModel reads the model of ONE conversation from
// `<root>/<metadata.conversations>/<uuid>.db` (best effort, mode=ro). Rows
// are inspected newest-first (`idx DESC`): the newest non-empty slug wins;
// when no row has a slug, the newest non-empty display name is returned.
// Missing `.db` (opaque `.pb`-only conversation) / unreadable / malformed →
// "" (UNKNOWN, honest).
func (s *JSONLBrainScan) readConversationModel(root, uuid string) string {
	dir := strings.TrimSpace(s.params.Metadata.Conversations)
	if dir == "" {
		return ""
	}
	dbPath := filepath.Join(root, filepath.FromSlash(dir), uuid+".db")
	if st, err := os.Stat(dbPath); err != nil || st.IsDir() {
		return ""
	}
	db, _, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return ""
	}
	defer db.Close()
	const q = `SELECT data FROM gen_metadata ORDER BY idx DESC`
	if err := assertReadOnlySQL(q); err != nil {
		return ""
	}
	rows, err := db.Query(q)
	if err != nil {
		return ""
	}
	defer rows.Close()
	display := ""
	for n := 0; rows.Next() && n < maxBrainMetadataRows; n++ {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			continue
		}
		slug, disp := antigravityModelFromBlob(data)
		if slug != "" {
			return slug
		}
		if display == "" && disp != "" {
			display = disp
		}
	}
	return display
}

// sessionMetadata resolves the LOCAL-ONLY metadata of one conversation:
// title/workspace from the summaries protobuf, model from the per-conversation
// SQLite metadata when present.
func (s *JSONLBrainScan) sessionMetadata(root, uuid string, summaries map[string]brainSummary) (title, workspace, model string) {
	if summ, ok := summaries[uuid]; ok {
		title = summ.Title
		workspace = fileURIToPath(summ.WorkspaceURI)
	}
	model = s.readConversationModel(root, uuid)
	return title, workspace, model
}
