package redact

// Redaction policy §6.2 — three layers; privacy is the GATE:
//
//  1. Closed allowlist: only fields in the manifest's `allow` pass;
//     EVERYTHING else is discarded AT THE BOUNDARY, without logging what was
//     discarded.
//  2. (In the extractor, before this layer) the body/transcript NEVER
//     enters the daemon's data structures; this layer additionally rechecks
//     that no content field is declared in the allowlist (New rejects it).
//  3. Local hash: fields in `hash` (paths and project slugs) are NEVER
//     persisted in cleartext: HMAC-SHA256 with the local key → project_hash.
//
// NEVER stored (neither in the buffer nor in logs nor in attrs) — §6.2:
// transcript content, tool args/results, absolute paths in cleartext in
// cursors.fuente or agent_id (C4), raw lines in parser errors (D1).
// The privacy canary (§9.2) sweeps all of this.

import (
	"fmt"
	"regexp"
	"strings"
)

// Redactor applies the §6.2 layers to the fields extracted by the parser.
type Redactor struct {
	allow         map[string]struct{} // exact allowed fields (§3.1 `allow`)
	allowPrefixes map[string]struct{} // ancestors of nested fields (e.g. "usage" for "usage.input_tokens")
	hash          map[string]struct{} // fields to hash (§3.1 `hash`)
	hashPrefixes  map[string]struct{}
	key           *Key
}

func splitExactYPrefijos(fields []string) (exact, prefijos map[string]struct{}) {
	exact = make(map[string]struct{}, len(fields))
	prefijos = make(map[string]struct{})
	for _, f := range fields {
		exact[f] = struct{}{}
		partes := strings.Split(f, ".")
		for i := 1; i < len(partes); i++ {
			prefijos[strings.Join(partes[:i], ".")] = struct{}{}
		}
	}
	return exact, prefijos
}

// New builds the redactor from the manifest (§3.1: `allow` and `hash`).
// Strict validation: a CONTENT field declared in allow or hash is rejected
// at the boundary (§6.2 NEVER: content never passes, even when configured).
// key is required: without a local key there is no hash.
func New(allow []string, hash []string, key *Key) (*Redactor, error) {
	if key == nil {
		return nil, fmt.Errorf("redact: local key required (§6.2: no local key, no local hash)")
	}
	for _, f := range allow {
		if IsContentField(f) {
			return nil, fmt.Errorf("redact: content field %q declared in `allow` — content NEVER crosses the boundary (§6.2)", f)
		}
	}
	for _, f := range hash {
		if IsContentField(f) {
			return nil, fmt.Errorf("redact: content field %q declared in `hash` (§6.2)", f)
		}
	}
	r := &Redactor{key: key}
	r.allow, r.allowPrefixes = splitExactYPrefijos(allow)
	r.hash, r.hashPrefixes = splitExactYPrefijos(hash)
	return r, nil
}

// Key exposes the local key (for hash_key_id in meta, R8).
func (r *Redactor) Key() *Key { return r.key }

// Redact applies layers 1 and 3 to the extracted fields (§6.2):
//   - field in `hash` → replaced by its <field>_hash (local HMAC; e.g.
//     project_slug → project_hash: never the cleartext path/slug, C4);
//   - field in `allow` → passes (after the pattern redactor, layer 3);
//   - any other field → discarded at the boundary, WITHOUT logging (§6.2).
//
// Nested fields declared with dot notation (e.g.
// "usage.input_tokens", §3.3) are resolved by descending ONLY through the
// declared path: an undeclared sibling map dies at the boundary without being copied.
func (r *Redactor) Redact(fields map[string]any) map[string]any {
	out := make(map[string]any, len(fields))
	r.walkMap("", fields, out)
	return out
}

func (r *Redactor) walkMap(prefix string, m map[string]any, out map[string]any) {
	for k, v := range m {
		name := k
		if prefix != "" {
			name = prefix + "." + k
		}
		r.walk(name, v, out)
	}
}

func (r *Redactor) walk(name string, v any, out map[string]any) {
	if _, ok := r.hash[name]; ok {
		out[HashFieldName(name)] = r.hashValue(v)
		return
	}
	if _, ok := r.allow[name]; ok {
		out[name] = redactValue(v)
		return
	}
	if m, ok := v.(map[string]any); ok {
		_, esAllowPrefix := r.allowPrefixes[name]
		_, esHashPrefix := r.hashPrefixes[name]
		if esAllowPrefix || esHashPrefix {
			r.walkMap(name, m, out)
		}
		return
	}
	// layer 1: discard at the boundary, without logging what was discarded (§6.2)
}

// hashValue converts the value of a field declared in `hash` to its local HMAC.
func (r *Redactor) hashValue(v any) string {
	switch t := v.(type) {
	case string:
		return r.key.HMACProject(t)
	default:
		return r.key.HMACProject(fmt.Sprint(t))
	}
}

// HashFieldName names the hashed field (§6.2): project_slug →
// project_hash (the name persisted by agents.project_hash and attrs); all
// other hashed fields get the _hash suffix.
func HashFieldName(field string) string {
	if field == "project_slug" {
		return "project_hash"
	}
	return field + "_hash"
}

// redactValue applies the pattern redactor (layer 3, R4-like) to the
// strings that have already passed the allowlist: API keys, Bearer tokens,
// emails, and paths with home user names → [redacted].
func redactValue(v any) any {
	switch t := v.(type) {
	case string:
		return PatternRedact(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = redactValue(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = redactValue(e)
		}
		return out
	default:
		return v
	}
}

var patternRedactions = []struct {
	re   *regexp.Regexp
	repl string
}{
	// API keys: sk-… and mgf_… (§6.2 layer 3).
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{6,}\b`), "[redacted]"},
	{regexp.MustCompile(`\bmgf_[A-Za-z0-9_-]{6,}\b`), "[redacted]"},
	// Authorization tokens: Bearer …
	{regexp.MustCompile(`\bBearer\s+[A-Za-z0-9._~+/=-]{8,}\b`), "Bearer [redacted]"},
	// Emails.
	{regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+\b`), "[redacted-email]"},
	// Paths with home user names (§6.2): C:\Users\X\…, /Users/X/…,
	// /home/X/… — the path form is preserved, the name is hidden.
	{regexp.MustCompile(`([A-Za-z]:\\[Uu]sers\\|\\[Uu]sers\\|/[Uu]sers/|/home/)([^\\/:*?"<>|\s]+)`), "$1[redacted-user]"},
}

// PatternRedact applies the pattern redactor (layer 3 of §6.2).
func PatternRedact(s string) string {
	for _, pr := range patternRedactions {
		s = pr.re.ReplaceAllString(s, pr.repl)
	}
	return s
}

// contentFields are the field names that are, by design, transcript
// CONTENT (§6.2 NEVER): they can never be declared in allow/hash (New
// rejects them) and serve as executable documentation of the boundary. The
// list includes CREDENTIAL NAMES: declaring them in allow/hash must not even
// be possible (rejection in New, §6.2); it is not enough for layer 3 to mask
// them or for the canary to sweep them afterward.
var contentFields = map[string]struct{}{
	"api_key": {}, "args": {}, "arguments": {}, "authorization": {}, "body": {},
	"content": {}, "diff": {}, "key": {}, "message": {}, "messages": {},
	"output": {}, "outputs": {}, "password": {}, "prompt": {}, "prompts": {},
	"raw": {}, "response": {}, "responses": {}, "result": {}, "results": {},
	"secret": {}, "text": {}, "token": {}, "tool_input": {}, "tool_output": {},
	"tool_args": {}, "tool_results": {}, "transcript": {},
}

// IsContentField reports whether a declared field is CONTENT (§6.2 NEVER).
// It matches the final segment (e.g. "message.content" is also content).
func IsContentField(field string) bool {
	name := field
	if i := strings.LastIndexAny(field, "."); i >= 0 {
		name = field[i+1:]
	}
	_, ok := contentFields[strings.ToLower(name)]
	return ok
}
