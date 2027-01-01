package parse

// Antigravity subagent links (empirical capture 2026-12-30): each Antigravity
// subagent has its OWN brain/<child-uuid>/ directory and transcript, and the
// PARENT's brain directory holds `.system_generated/subagents/<child-uuid>.json`:
//
//	{"conversationId":"<child-uuid>",
//	 "subagentDescriptor":{"typeName":"...","role":"..."},
//	 "state":"SUBAGENT_STATE_ALIVE","spawnStepIndex":88,
//	 "workspaceUris":["file:///..."]}
//
// `conversationId` resolves the verified parent link. The descriptor role (or
// typeName when role is empty) is read ONLY as the child's LOCAL-ONLY display
// name (v1.19, convention "<session> · <subagent> - <id>"): the daemon
// pattern-redacts it before persisting to agent_locations.subagent, and it
// NEVER enters samples/attrs/display_name/--json/export/outbox (§6.2). The
// rest of the record (state, spawnStepIndex, workspaceUris) is ignored.
//
// A link is resolved ONLY when:
//   - the parent record lives under a session directory that exists in this
//     same root (verified parent);
//   - conversationId is a valid UUID, is not the parent itself, and the child
//     session directory exists in this same root (verified child);
//   - exactly ONE parent claims the child (duplicate files under the same
//     parent are deduplicated; conflicting parents are ambiguous → unresolved).
//
// Anything else (missing/malformed/oversized record, dangling child, ambiguous
// claim) leaves the link unresolved: the child stays a root (D6/X2/H2 analog;
// never guess a relationship).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// maxBrainSubagentLinkBytes bounds ONE link record read (the real records are
// ~300 bytes; a corrupt/huge file is skipped without loading it).
const maxBrainSubagentLinkBytes = 64 * 1024

// brainSubagentDescriptor is the display-name part of a link record: role is
// the human name ("Contact Page UI Designer"), typeName the technical kind
// ("contact-ui-designer"). LOCAL-ONLY metadata of a verified child.
type brainSubagentDescriptor struct {
	TypeName string `json:"typeName"`
	Role     string `json:"role"`
}

// brainSubagentLink is the link record read from the parent's subagents dir.
type brainSubagentLink struct {
	ConversationID     string                  `json:"conversationId"`
	SubagentDescriptor brainSubagentDescriptor `json:"subagentDescriptor"`
}

// brainSubagentInfo is the verified relation of ONE child session.
type brainSubagentInfo struct {
	ParentAgentID string // '<harness>:<parent-uuid>'
	Subagent      string // LOCAL-ONLY display name (role, else typeName); "" = unknown
}

// displayName returns the child's LOCAL-ONLY display name: role preferred,
// typeName as fallback. Empty when neither is present (honest).
func (l brainSubagentLink) displayName() string {
	if s := strings.TrimSpace(l.SubagentDescriptor.Role); s != "" {
		return s
	}
	return strings.TrimSpace(l.SubagentDescriptor.TypeName)
}

// readBrainSubagentLinks builds child uuid → verified parent link from the
// session directories listed in names (all already under sessionRoot).
// Missing subagents dirs are data, not errors; best effort, never fails the scan.
func (s *JSONLBrainScan) readBrainSubagentLinks(sessionRoot string, names []string) map[string]brainSubagentInfo {
	if strings.TrimSpace(s.params.Subagents) == "" || len(names) == 0 {
		return nil
	}
	existing := make(map[string]struct{}, len(names))
	for _, n := range names {
		existing[n] = struct{}{}
	}
	// child uuid → parent uuid → display name (duplicate records from the
	// SAME parent are one claim; the first non-empty name wins deterministically
	// because os.ReadDir sorts entries by name).
	claims := map[string]map[string]string{}
	for _, parent := range names {
		dir := filepath.Join(sessionRoot, parent, filepath.FromSlash(s.params.Subagents))
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue // no subagents dir (or unreadable): no verified link from here
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			st, serr := os.Stat(p)
			if serr != nil || st.IsDir() || st.Size() <= 0 || st.Size() > maxBrainSubagentLinkBytes {
				continue
			}
			data, rerr := os.ReadFile(p)
			if rerr != nil {
				continue
			}
			var rec brainSubagentLink
			if jerr := json.Unmarshal(data, &rec); jerr != nil {
				continue
			}
			child := strings.TrimSpace(rec.ConversationID)
			if !isUUIDDir(child) || child == parent {
				continue
			}
			if _, ok := existing[child]; !ok {
				continue // dangling: the child session is not in this root
			}
			set := claims[child]
			if set == nil {
				set = map[string]string{}
				claims[child] = set
			}
			name, seen := set[parent]
			if !seen || (name == "" && rec.displayName() != "") {
				set[parent] = rec.displayName()
			}
		}
	}
	out := map[string]brainSubagentInfo{}
	for child, parents := range claims {
		if len(parents) != 1 {
			continue // ambiguous: two different parents claim the child → root
		}
		for parent, name := range parents {
			if _, ok := existing[parent]; !ok {
				continue
			}
			out[child] = brainSubagentInfo{
				ParentAgentID: agentIDJSONL(s.manifest.Harness, parent),
				Subagent:      name,
			}
		}
	}
	return out
}
