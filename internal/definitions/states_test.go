package definitions

import (
	"testing"

	"github.com/mirlum/scout/internal/defsource"
)

// agentOccAt builds an agent occurrence at a concrete path (the workdir-aware
// link keys on the path, so the tests use realistic project paths).
func agentOccAt(harness, name, path string) Occurrence {
	return Occurrence{Kind: defsource.KindAgent, Name: name, Harness: harness, Path: path, ReadStatus: ReadOK}
}

func skillOccAt(harness, name, path string) Occurrence {
	return Occurrence{Kind: defsource.KindSkill, Name: name, Harness: harness, Path: path, ReadStatus: ReadOK}
}

func TestLinkAndDeriveInUseAndWaiting(t *testing.T) {
	const wd = "/work/managent"
	occs := []Occurrence{
		agentOccAt("opencode", "reviewer", wd+"/.opencode/agent/reviewer.md"),
		agentOccAt("opencode", "architect", wd+"/.opencode/agent/architect.md"),
	}
	sessions := []SessionRef{
		{AgentID: "opencode:ses_a", Harness: "opencode", Agent: "reviewer", WorkDir: wd},
		{AgentID: "opencode:ses_b", Harness: "opencode", Agent: "reviewer", WorkDir: wd},
		// architect: no session → waiting.
	}
	links, states, orphans := LinkAndDerive(occs, sessions)
	if len(links) != 2 {
		t.Fatalf("links = %d, want 2", len(links))
	}
	if len(orphans) != 0 {
		t.Fatalf("orphans = %v, want none", orphans)
	}
	byName := map[string]State{}
	for _, s := range states {
		byName[s.Name] = s
	}
	if byName["reviewer"].Status != StatusInUse || byName["reviewer"].Sessions != 2 {
		t.Errorf("reviewer = %+v, want in use (2)", byName["reviewer"])
	}
	if byName["architect"].Status != StatusWaiting {
		t.Errorf("architect = %+v, want waiting", byName["architect"])
	}
}

// TestLinkAndDeriveWorkdirAwareness is the REGRESSION test for the conflation
// bug: the same agent name in two projects must NOT be linked across them. A
// managent session links ONLY to managent's reviewer; ND's reviewer (no sessions
// in ND) stays waiting.
func TestLinkAndDeriveWorkdirAwareness(t *testing.T) {
	occs := []Occurrence{
		agentOccAt("opencode", "reviewer", "/work/managent/.opencode/agent/reviewer.md"),
		agentOccAt("opencode", "reviewer", "/work/ND/.opencode/agent/reviewer.md"),
	}
	sessions := []SessionRef{
		{AgentID: "opencode:ses_m", Harness: "opencode", Agent: "reviewer", WorkDir: "/work/managent"},
	}
	_, states, _ := LinkAndDerive(occs, sessions)
	inUse, waiting := 0, 0
	for _, s := range states {
		if s.Name != "reviewer" {
			continue
		}
		if s.Status == StatusInUse {
			inUse++
			if s.Path != "/work/managent/.opencode/agent/reviewer.md" {
				t.Errorf("linked the WRONG reviewer: %q", s.Path)
			}
		} else {
			waiting++
		}
	}
	if inUse != 1 || waiting != 1 {
		t.Fatalf("inUse=%d waiting=%d, want 1/1 (ND must stay waiting)", inUse, waiting)
	}
}

func TestLinkAndDeriveSkillIsWaiting(t *testing.T) {
	occs := []Occurrence{skillOccAt("opencode", "python-quality-setup", "/work/ND/.opencode/skills/python-quality-setup")}
	// A session in ND that "ran" the skill name: skills are NOT linked (opencode
	// does not record skill usage per session), so the skill stays waiting.
	sessions := []SessionRef{{AgentID: "opencode:ses_x", Harness: "opencode", Agent: "python-quality-setup", WorkDir: "/work/ND"}}
	_, states, _ := LinkAndDerive(occs, sessions)
	if len(states) != 1 || states[0].Status != StatusWaiting {
		t.Fatalf("skill state = %+v, want waiting (skills are not linked)", states)
	}
}

func TestLinkAndDeriveOrphan(t *testing.T) {
	const wd = "/work/managent"
	occs := []Occurrence{agentOccAt("opencode", "reviewer", wd+"/.opencode/agent/reviewer.md")}
	sessions := []SessionRef{
		{AgentID: "opencode:ses_x", Harness: "opencode", Agent: "ghost-agent", WorkDir: wd}, // no definition
		{AgentID: "opencode:ses_y", Harness: "opencode", Agent: "reviewer", WorkDir: wd},    // defined
	}
	_, _, orphans := LinkAndDerive(occs, sessions)
	if len(orphans) != 1 || orphans[0].Agent != "ghost-agent" {
		t.Fatalf("orphans = %+v, want ghost-agent", orphans)
	}
}

func TestLinkAndDeriveBuiltinIsNotOrphan(t *testing.T) {
	const wd = "/work/managent"
	occs := []Occurrence{agentOccAt("opencode", "reviewer", wd+"/.opencode/agent/reviewer.md")}
	sessions := []SessionRef{
		{AgentID: "opencode:ses_1", Harness: "opencode", Agent: "build", WorkDir: wd},
		{AgentID: "opencode:ses_2", Harness: "opencode", Agent: "general", WorkDir: wd},
		{AgentID: "opencode:ses_3", Harness: "opencode", Agent: "plan", WorkDir: wd},
	}
	_, _, orphans := LinkAndDerive(occs, sessions)
	if len(orphans) != 0 {
		t.Fatalf("built-in agents reported as orphans: %+v", orphans)
	}
}

func TestLinkAndDeriveEmptyAgentIgnored(t *testing.T) {
	const wd = "/work/managent"
	occs := []Occurrence{agentOccAt("opencode", "reviewer", wd+"/.opencode/agent/reviewer.md")}
	sessions := []SessionRef{{AgentID: "opencode:ses_z", Harness: "opencode", Agent: "", WorkDir: wd}}
	links, states, orphans := LinkAndDerive(occs, sessions)
	if len(links) != 0 || len(orphans) != 0 {
		t.Fatalf("links=%d orphans=%d, want 0/0", len(links), len(orphans))
	}
	if len(states) != 1 || states[0].Status != StatusWaiting {
		t.Fatalf("states = %+v, want reviewer waiting", states)
	}
}

// TestLinkAndDeriveNoWorkdirNoLink: a session WITHOUT a workdir cannot be
// attributed to a definition (honesty: no invention, no conflation) → the
// definition stays waiting and the session is not an orphan (we cannot know).
func TestLinkAndDeriveNoWorkdirNoLink(t *testing.T) {
	occs := []Occurrence{agentOccAt("opencode", "reviewer", "/work/managent/.opencode/agent/reviewer.md")}
	sessions := []SessionRef{{AgentID: "opencode:ses_q", Harness: "opencode", Agent: "reviewer", WorkDir: ""}}
	_, states, orphans := LinkAndDerive(occs, sessions)
	if len(states) != 1 || states[0].Status != StatusWaiting {
		t.Fatalf("states = %+v, want waiting (no workdir, no link)", states)
	}
	if len(orphans) != 0 {
		t.Fatalf("orphans = %+v, want none (cannot attribute without workdir)", orphans)
	}
}

func TestPathUnder(t *testing.T) {
	cases := []struct {
		root, p string
		want    bool
	}{
		{"/work/managent", "/work/managent/.opencode/agent/reviewer.md", true},
		{"/work/managent", "/work/managent", true},        // the root itself
		{"/work/managent", "/work/managent2/x.md", false}, // a string-prefix, NOT a path-component prefix
		{"/work/managent", "/work/ND/.opencode/agent/r.md", false},
		{"", "/work/x.md", false},
		{`C:\Users\Casa\Documents\ND`, `C:/Users/Casa/Documents/ND/.opencode/agent/reviewer.md`, true}, // mixed separators + case
	}
	for _, c := range cases {
		if got := pathUnder(c.root, c.p); got != c.want {
			t.Errorf("pathUnder(%q, %q) = %v, want %v", c.root, c.p, got, c.want)
		}
	}
}
