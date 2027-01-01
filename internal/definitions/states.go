package definitions

// States and links (spec §2.1/§6.3): the STATE of a definition is DERIVED at
// read time (never stored), from its occurrences + the observed sessions:
//
//   - waiting:      the definition exists on disk but NO session ran it.
//   - in use:       N sessions ran it (the link is MEASURED).
//   - huérfana:     a session ran a NON-builtin agent with no definition on
//                   disk (the "used-but-undefined" alarm — a moved/deleted
//                   definition, spec 6.1).
//
// LINKING IS WORKDIR-AWARE (the crux): a session links to a definition when
// the session ran THAT agent (the name matches) AND the definition's path lies
// UNDER the session's workdir. Without the workdir, the same agent name in two
// projects (managent's `reviewer` and ND's `reviewer`) would be conflated — a
// managent session would light up ND's definition. With it, ND (no sessions in
// ND) stays `waiting` and managent's sessions link only to managent's copy.
//
// Movement detection (the same fingerprint in a new path = MOVED) needs the
// occurrence HISTORY across cycles (the persisted table + the daemon); it is a
// later refinement on top of these states.

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/mirlum/scout/internal/defsource"
)

// Definition states (derived, never stored).
const (
	StatusWaiting = "waiting"
	StatusInUse   = "in use"
)

// Link ties a definition to a session that USED it (the definition_links row).
// Origin is "measured" (the session names the agent it ran with — opencode
// session_v2.agent). Skill linkage is [A VERIFICAR]: opencode does not record
// skill usage per session, so skills are never linked (always waiting).
type Link struct {
	Kind    defsource.Kind
	Name    string
	Harness string
	AgentID string // the session that used it (agents.agent_id, identity contract v1)
	Origin  string // measured | estimated
}

// SessionRef is the MINIMUM session data needed to link: the buffer exposes it
// (the harness + the agent the session ran with + the session workdir).
type SessionRef struct {
	AgentID string
	Harness string
	Agent   string // the agent name ("" when the harness does not expose it)
	WorkDir string // the session's project workdir (LOCAL-ONLY); "" = unknown
}

// State is the derived state of ONE occurrence (a physical definition). The
// path/scope ride along so the caller can join a state back to its occurrence
// (the same agent name in two projects is TWO definitions, two states).
type State struct {
	Kind     defsource.Kind
	Name     string
	Harness  string
	Scope    string
	Path     string
	Status   string // waiting | in use
	Sessions int    // linked sessions (0 when waiting)
}

// builtinAgents: the opencode agents that have NO definition file (built-in).
// A session that ran one is NOT an orphan. [A VERIFICAR] per harness: these are
// the OpenCode built-ins (build/plan primaries + the general/explore subagents);
// an unknown agent with no definition is reported as an orphan (RN-06 honesty —
// a visible alarm beats a silent gap, and the owner confirms built-in vs moved).
var builtinAgents = map[string]bool{
	"build": true, "plan": true, "general": true, "explore": true,
}

// LinkAndDerive links the sessions to the discovered occurrences and derives
// the state of EACH occurrence. It returns:
//   - links:   the measured session↔definition links (agents only).
//   - states:  one per distinct occurrence (agents: in use by workdir-aware
//     links; skills: waiting — opencode does not record skill usage).
//   - orphans: sessions that ran a NON-builtin agent with no definition under
//     their workdir (the used-but-undefined alarm).
//
// It is PURE (no I/O): the caller feeds the occurrences (Scan) + the sessions
// (from the buffer), reusable by the daemon and the CLI alike.
func LinkAndDerive(occs []Occurrence, sessions []SessionRef) (links []Link, states []State, orphans []SessionRef) {
	// One state per distinct occurrence (kind|harness|name|path).
	type acc struct {
		occ  Occurrence
		n    int
		seen bool
	}
	order := []string{}
	byKey := map[string]*acc{}
	keyOf := func(o Occurrence) string {
		return string(o.Kind) + "|" + o.Harness + "|" + o.Name + "|" + o.Path
	}
	for _, o := range occs {
		k := keyOf(o)
		if a, ok := byKey[k]; ok {
			_ = a
			continue
		}
		byKey[k] = &acc{occ: o, seen: true}
		order = append(order, k)
	}
	// The agent names DEFINED somewhere (per harness): the orphan alarm is
	// "used-but-UNDEFINED", so an agent that exists in ANY project is not an
	// orphan (it may simply be unattributable to this session's workdir).
	defined := map[string]bool{}
	for _, k := range order {
		o := byKey[k].occ
		if o.Kind == defsource.KindAgent {
			defined[o.Harness+"|"+o.Name] = true
		}
	}
	// Link each session to the occurrences it ran under its workdir (the
	// workdir-aware attribution that feeds the states).
	orphanSeen := map[string]bool{} // dedup the alarm by harness+agent
	for _, s := range sessions {
		if s.Agent == "" {
			continue // the harness does not expose the agent: no link, no orphan
		}
		for _, k := range order {
			a := byKey[k]
			o := a.occ
			if o.Kind != defsource.KindAgent {
				continue // skills are not linked (no per-session record)
			}
			if o.Harness != s.Harness || o.Name != s.Agent {
				continue
			}
			if !pathUnder(s.WorkDir, o.Path) {
				continue // the definition is NOT under this session's workdir
			}
			a.n++
			links = append(links, Link{Kind: o.Kind, Name: o.Name, Harness: o.Harness, AgentID: s.AgentID, Origin: "measured"})
		}
		// Orphan = used-but-UNDEFINED: a non-built-in agent with NO definition
		// anywhere (the moved/deleted alarm; RN-06 honesty — a visible alarm
		// beats a silent gap, and the owner confirms built-in vs moved). The
		// alarm is deduped by harness+agent (39 sessions running it = ONE alarm).
		if !builtinAgents[s.Agent] && s.Harness != "" && !defined[s.Harness+"|"+s.Agent] && !orphanSeen[s.Harness+"|"+s.Agent] {
			orphanSeen[s.Harness+"|"+s.Agent] = true
			orphans = append(orphans, s)
		}
	}
	// Materialize the states (deterministic order: kind, harness, scope, name).
	for _, k := range order {
		a := byKey[k]
		o := a.occ
		st := State{Kind: o.Kind, Name: o.Name, Harness: o.Harness, Scope: o.Scope, Path: o.Path, Status: StatusWaiting}
		if o.Kind == defsource.KindAgent && a.n > 0 {
			st.Status = StatusInUse
			st.Sessions = a.n
		}
		states = append(states, st)
	}
	sort.Slice(states, func(i, j int) bool {
		x, y := states[i], states[j]
		if x.Kind != y.Kind {
			return x.Kind < y.Kind
		}
		if x.Harness != y.Harness {
			return x.Harness < y.Harness
		}
		if x.Scope != y.Scope {
			return x.Scope < y.Scope
		}
		if x.Name != y.Name {
			return x.Name < y.Name
		}
		return x.Path < y.Path
	})
	return links, states, orphans
}

// pathUnder reports whether p lies under root (a path-component prefix, not a
// string prefix: /a/bc is NOT under /a/b). Case-insensitive (Windows paths);
// forward slashes on both sides (O1). An empty root never matches.
func pathUnder(root, p string) bool {
	r := strings.TrimRight(filepath.ToSlash(root), "/")
	pp := filepath.ToSlash(p)
	if r == "" || pp == "" {
		return false
	}
	if strings.EqualFold(pp, r) {
		return true
	}
	return len(pp) > len(r) && strings.EqualFold(pp[:len(r)+1], r+"/")
}
