package definitions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/defsource"
	"github.com/mirlum/scout/internal/redact"
)

func scanKey(t *testing.T) *redact.Key {
	t.Helper()
	k, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

const agentMD = "---\ndescription: Revisa el código\nmode: subagent\n---\n# cuerpo\n"

// TestScanAgentsNameIsTheFile: each top-level *.md in an agent folder is one
// agent; the NAME is the file name (opencode convention — the frontmatter has
// description/mode, NOT the name).
func TestScanAgentsNameIsTheFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "reviewer.md"), agentMD)
	writeFile(t, filepath.Join(dir, "architect.md"), agentMD)
	writeFile(t, filepath.Join(dir, "devops.md"), agentMD)

	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Harness: "opencode", Kind: defsource.KindAgent,
			Scope: defsource.ScopeDeclared, Path: dir, Origin: defsource.OriginDeclared,
		}},
	}
	occs, err := s.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(occs) != 3 {
		t.Fatalf("occurrences = %d, want 3: %+v", len(occs), occs)
	}
	names := map[string]bool{}
	for _, o := range occs {
		names[o.Name] = true
		if o.Kind != defsource.KindAgent {
			t.Errorf("kind = %q, want agent", o.Kind)
		}
		if o.Certainty != "media" {
			t.Errorf("certainty = %q, want media (declared source)", o.Certainty)
		}
		if o.Fingerprint == "" {
			t.Error("empty fingerprint")
		}
	}
	for _, n := range []string{"reviewer", "architect", "devops"} {
		if !names[n] {
			t.Errorf("missing agent %q (the name must be the file name)", n)
		}
	}
}

// TestScanAgentsDefaultSourceIsHighCertainty: a conventional (default) source
// is recognized with alta certainty (spec §2).
func TestScanAgentsDefaultSourceIsHighCertainty(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "reviewer.md"), agentMD)
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Harness: "opencode", Kind: defsource.KindAgent,
			Scope: defsource.ScopeGlobal, Path: dir, Origin: defsource.OriginDefault,
		}},
	}
	occs, _ := s.Scan()
	if len(occs) != 1 || occs[0].Certainty != "alta" {
		t.Fatalf("got %+v, want 1 occurrence with alta certainty", occs)
	}
}

// TestScanAgentsSkipsNonDefinitions: a .md without valid frontmatter is not an
// occurrence (the candidate confirmation flow is a later refinement).
func TestScanAgentsSkipsNonDefinitions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "reviewer.md"), agentMD)
	writeFile(t, filepath.Join(dir, "README.md"), "# Solo un readme, no un agente\n")
	writeFile(t, filepath.Join(dir, "notas.txt"), "texto")
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Kind: defsource.KindAgent, Scope: defsource.ScopeDeclared, Path: dir, Origin: defsource.OriginDeclared,
		}},
	}
	occs, _ := s.Scan()
	if len(occs) != 1 || occs[0].Name != "reviewer" {
		t.Fatalf("got %+v, want only the reviewer agent", occs)
	}
}

// TestScanSkillsNameFromFrontmatter: each subfolder with a skill.md/SKILL.md
// (case-insensitive) is one skill; the name comes from the frontmatter `name`.
func TestScanSkillsNameFromFrontmatter(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "python-quality-setup", "skill.md"),
		"---\nname: python-quality-setup\ndescription: Configura linter\n---\n# cuerpo\n")
	writeFile(t, filepath.Join(dir, "react-setup", "SKILL.md"),
		"---\nname: react-setup\ndescription: ESLint+Prettier\n---\n# cuerpo\n")
	// A subfolder WITHOUT a skill file is not a skill.
	writeFile(t, filepath.Join(dir, "no-skill", "readme.txt"), "x")

	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Harness: "opencode", Kind: defsource.KindSkill,
			Scope: defsource.ScopeDeclared, Path: dir, Origin: defsource.OriginDeclared,
		}},
	}
	occs, err := s.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(occs) != 2 {
		t.Fatalf("occurrences = %d, want 2: %+v", len(occs), occs)
	}
	names := map[string]bool{}
	for _, o := range occs {
		names[o.Name] = true
		if o.Kind != defsource.KindSkill {
			t.Errorf("kind = %q, want skill", o.Kind)
		}
	}
	if !names["python-quality-setup"] || !names["react-setup"] {
		t.Errorf("names = %v, want python-quality-setup + react-setup (frontmatter name)", names)
	}
}

// TestScanSkillsNameFallbackToFolder: a skill without a frontmatter name falls
// back to the folder name.
func TestScanSkillsNameFallbackToFolder(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "mi-skill", "skill.md"), "---\ndescription: d\n---\n")
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Kind: defsource.KindSkill, Scope: defsource.ScopeDeclared, Path: dir, Origin: defsource.OriginDeclared,
		}},
	}
	occs, _ := s.Scan()
	if len(occs) != 1 || occs[0].Name != "mi-skill" {
		t.Fatalf("got %+v, want the folder name as fallback", occs)
	}
}

// TestScanProjectScopeResolvesWorkDirs: a project-scope source resolves against
// each workdir (managent-like), not against a fixed path.
func TestScanProjectScopeResolvesWorkDirs(t *testing.T) {
	wd := t.TempDir()
	writeFile(t, filepath.Join(wd, ".opencode", "agent", "reviewer.md"), agentMD)
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Harness: "opencode", Kind: defsource.KindAgent,
			Scope: defsource.ScopeProject, Path: ".opencode/agent", Origin: defsource.OriginDefault,
		}},
		WorkDirs: []string{wd},
	}
	occs, _ := s.Scan()
	if len(occs) != 1 || occs[0].Name != "reviewer" {
		t.Fatalf("got %+v, want the agent resolved under the workdir", occs)
	}
}

// TestScanMissingSourceIsNotAnError: a source whose folder does not exist yields
// no occurrences and no error (the folder is simply not there).
func TestScanMissingSourceIsNotAnError(t *testing.T) {
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Kind: defsource.KindAgent, Scope: defsource.ScopeDeclared,
			Path: filepath.Join(t.TempDir(), "no-existe"), Origin: defsource.OriginDeclared,
		}},
	}
	occs, err := s.Scan()
	if err != nil {
		t.Fatalf("missing source errored: %v", err)
	}
	if len(occs) != 0 {
		t.Fatalf("got %+v, want none", occs)
	}
}

// TestScanNilKeyErrors: a scanner without a local key is a clear error (§6.2).
func TestScanNilKeyErrors(t *testing.T) {
	s := &Scanner{Sources: []defsource.Source{{Kind: defsource.KindAgent, Scope: defsource.ScopeDeclared, Path: t.TempDir()}}}
	if _, err := s.Scan(); err == nil {
		t.Fatal("nil key did not error")
	}
}

// TestScanProjectLabel: a declared root following the harness convention
// (.../ND/.opencode/agent) gets the PROJECT label "ND" (the folder before the
// convention); a project-scope source gets the workdir basename. The status
// sections group by this label.
func TestScanProjectLabel(t *testing.T) {
	dir := t.TempDir()
	nd := filepath.Join(dir, "ND", ".opencode", "agent")
	writeFile(t, filepath.Join(nd, "reviewer.md"), agentMD)
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Kind: defsource.KindAgent, Scope: defsource.ScopeDeclared, Path: nd, Origin: defsource.OriginDeclared,
		}},
	}
	occs, _ := s.Scan()
	if len(occs) != 1 {
		t.Fatalf("occurrences = %d, want 1", len(occs))
	}
	if occs[0].Project != "ND" {
		t.Errorf("project label = %q, want ND", occs[0].Project)
	}
}

func TestScanProjectScopeLabelIsWorkdir(t *testing.T) {
	wd := t.TempDir()
	// Name the workdir's last component deterministically.
	wd = filepath.Join(wd, "managent")
	writeFile(t, filepath.Join(wd, ".opencode", "agent", "reviewer.md"), agentMD)
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{{
			Harness: "opencode", Kind: defsource.KindAgent, Scope: defsource.ScopeProject,
			Path: ".opencode/agent", Origin: defsource.OriginDefault,
		}},
		WorkDirs: []string{wd},
	}
	occs, _ := s.Scan()
	if len(occs) != 1 || occs[0].Project != "managent" {
		t.Fatalf("project = %q, want managent (the workdir basename)", occs[0].Project)
	}
}

// TestScanFingerprintStable: scanning twice yields the same fingerprints
// (deterministic — the basis for change/move detection).
func TestScanFingerprintStable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "reviewer.md"), agentMD)
	src := defsource.Source{Kind: defsource.KindAgent, Scope: defsource.ScopeDeclared, Path: dir, Origin: defsource.OriginDeclared}
	s := &Scanner{Key: scanKey(t), Sources: []defsource.Source{src}}
	a, _ := s.Scan()
	b, _ := s.Scan()
	if len(a) != 1 || len(b) != 1 || a[0].Fingerprint != b[0].Fingerprint {
		t.Fatalf("fingerprint not stable: %v vs %v", a, b)
	}
}

// TestScanAntigravityLayout: verified on this host (2026-12-30, project
// Dondo): workspace definitions live under `.agents/agents/<name>.md`
// (frontmatter `name` wins; includes `description: >-` multi-line blocks) and
// `.agents/skills/<name>/SKILL.md`; the documented `<name>/agent.md` folder
// form is also recognized (one level deep). Project-scope sources resolve
// against the session workdir and take the project label from its basename.
func TestScanAntigravityLayout(t *testing.T) {
	base := t.TempDir()
	wd := filepath.Join(base, "Dondo")
	writeFile(t, filepath.Join(wd, ".agents", "agents", "dondo-code-reviewer.md"),
		"---\nname: dondo-code-reviewer\ndescription: >-\n  revisor de codigo\nsubagent: true\nmainAgent: false\ntools: [read_file, run_command]\n---\n# cuerpo\n")
	writeFile(t, filepath.Join(wd, ".agents", "agents", "folder-form", "agent.md"),
		"---\nname: folder-agent\ndescription: x\n---\n# cuerpo\n")
	writeFile(t, filepath.Join(wd, ".agents", "skills", "dondo-code-review", "SKILL.md"),
		"---\nname: dondo-code-review\ndescription: >-\n  revisa codigo\n---\n# cuerpo\n")
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{
			{Harness: "antigravity", Kind: defsource.KindAgent, Scope: defsource.ScopeProject, Path: ".agents/agents", Origin: defsource.OriginDefault},
			{Harness: "antigravity", Kind: defsource.KindSkill, Scope: defsource.ScopeProject, Path: ".agents/skills", Origin: defsource.OriginDefault},
		},
		WorkDirs: []string{wd},
	}
	occs, err := s.Scan()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Occurrence{}
	for _, o := range occs {
		got[string(o.Kind)+"|"+o.Name] = o
		if o.Harness != "antigravity" || o.Scope != "project" || o.Project != "Dondo" {
			t.Errorf("unexpected scope/harness/project: %+v", o)
		}
		if o.Certainty != "alta" {
			t.Errorf("certainty = %q, want alta (default source)", o.Certainty)
		}
		if o.ReadStatus != ReadOK || o.Fingerprint == "" {
			t.Errorf("bad read status/fingerprint: %+v", o)
		}
	}
	for _, k := range []string{"agent|dondo-code-reviewer", "agent|folder-agent", "skill|dondo-code-review"} {
		if _, ok := got[k]; !ok {
			t.Errorf("missing occurrence %q; got %+v", k, occs)
		}
	}
	if len(occs) != 3 {
		t.Fatalf("occurrences = %d, want 3: %+v", len(occs), occs)
	}
}

// TestScanAntigravityPlugins: Antigravity plugin bundles (verified on this
// host 2026-12-30: ~/.gemini/config/plugins/code-review-kit/{plugin.json,
// agents/code-reviewer.md, skills/code-review/SKILL.md}). A plugins container
// is scanned one level into each plugin's agents/ and skills/ folders; plugin
// skills are named "<plugin>:<skill>" like Antigravity exposes them.
func TestScanAntigravityPlugins(t *testing.T) {
	plugins := filepath.Join(t.TempDir(), "plugins")
	plug := filepath.Join(plugins, "code-review-kit")
	writeFile(t, filepath.Join(plug, "plugin.json"), `{"name":"code-review-kit"}`)
	writeFile(t, filepath.Join(plug, "agents", "code-reviewer.md"),
		"---\nname: code-reviewer\ndescription: >-\n  revisor global\nsubagent: true\nmainAgent: false\n---\n# cuerpo\n")
	writeFile(t, filepath.Join(plug, "skills", "code-review", "SKILL.md"),
		"---\nname: code-review\ndescription: >-\n  revisa\n---\n# cuerpo\n")
	// A plugin without agents/ or skills/ is not a definition source.
	writeFile(t, filepath.Join(plugins, "empty-plugin", "plugin.json"), `{"name":"empty-plugin"}`)

	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{
			{Harness: "antigravity", Kind: defsource.KindAgent, Scope: defsource.ScopeGlobal, Path: plugins, Origin: defsource.OriginDefault},
			{Harness: "antigravity", Kind: defsource.KindSkill, Scope: defsource.ScopeGlobal, Path: plugins, Origin: defsource.OriginDefault},
		},
	}
	occs, err := s.Scan()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Occurrence{}
	for _, o := range occs {
		got[string(o.Kind)+"|"+o.Name] = o
		if o.Harness != "antigravity" || o.Project != "global" || o.Certainty != "alta" {
			t.Errorf("unexpected occurrence: %+v", o)
		}
	}
	agent, ok := got["agent|code-reviewer"]
	if !ok {
		t.Fatalf("missing plugin agent code-reviewer: %+v", occs)
	}
	if !strings.Contains(agent.Path, "code-review-kit/agents/code-reviewer.md") {
		t.Errorf("agent path = %q, want inside the plugin bundle", agent.Path)
	}
	skill, ok := got["skill|code-review-kit:code-review"]
	if !ok {
		t.Fatalf("missing plugin skill code-review-kit:code-review: %+v", occs)
	}
	if !strings.Contains(skill.Path, "code-review-kit/skills/code-review") {
		t.Errorf("skill path = %q, want inside the plugin bundle", skill.Path)
	}
	if len(occs) != 2 {
		t.Fatalf("occurrences = %d, want 2: %+v", len(occs), occs)
	}
}

// TestScanCodexLayout: Codex CLI 0.180 conventions (verified in the container
// 2026-12-31): custom agents are TOML under .codex/agents/ (name field is the
// identity; developer_instructions is never stored, only the HMAC fingerprint)
// and skills are SKILL.md folders under .codex/skills/ (project) or
// ~/.codex/skills (global). The shared .agents/skills cross-tool location is
// covered by the antigravity source defaults.
func TestScanCodexLayout(t *testing.T) {
	base := t.TempDir()
	wd := filepath.Join(base, "proyecto-nuevo")
	writeFile(t, filepath.Join(wd, ".codex", "agents", "revisar-codigo.toml"),
		"name = \"revisar-codigo\"\ndescription = \"Revisa codigo del proyecto\"\ndeveloper_instructions = \"CANARY-INSTRUCTIONS-BODY\"\n")
	writeFile(t, filepath.Join(wd, ".codex", "skills", "revisar-codigo", "SKILL.md"),
		"---\nname: revisar-codigo\ndescription: Revisa cambios\n---\n# cuerpo\n")
	writeFile(t, filepath.Join(wd, ".codex", "agents", "bad.toml"), "not = = toml")
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{
			{Harness: "codex", Kind: defsource.KindAgent, Scope: defsource.ScopeProject, Path: ".codex/agents", Origin: defsource.OriginDefault},
			{Harness: "codex", Kind: defsource.KindSkill, Scope: defsource.ScopeProject, Path: ".codex/skills", Origin: defsource.OriginDefault},
		},
		WorkDirs: []string{wd},
	}
	occs, err := s.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(occs) != 2 {
		t.Fatalf("occurrences = %d, want 2 (agent TOML + skill; malformed TOML skipped): %+v", len(occs), occs)
	}
	byKind := map[defsource.Kind]Occurrence{}
	for _, o := range occs {
		byKind[o.Kind] = o
		if o.Harness != "codex" || o.Scope != "project" || o.Project != "proyecto-nuevo" || o.Certainty != "alta" || o.Fingerprint == "" {
			t.Errorf("unexpected occurrence: %+v", o)
		}
		if strings.Contains(fmt.Sprintf("%+v", o), "CANARY-INSTRUCTIONS-BODY") {
			t.Errorf("occurrence stores TOML instructions content: %+v", o)
		}
	}
	if a := byKind[defsource.KindAgent]; a.Name != "revisar-codigo" || !strings.HasSuffix(a.Path, ".codex/agents/revisar-codigo.toml") {
		t.Errorf("codex agent = %+v, want name from TOML name field", a)
	}
	if sk := byKind[defsource.KindSkill]; sk.Name != "revisar-codigo" || !strings.Contains(sk.Path, ".codex/skills/revisar-codigo") {
		t.Errorf("codex skill = %+v", sk)
	}
}

// TestScanAntigravityProjectPlugins: workspace plugins under
// <workdir>/.agents/plugins take the project label from the session workdir.
func TestScanAntigravityProjectPlugins(t *testing.T) {
	base := t.TempDir()
	wd := filepath.Join(base, "Dondo")
	writeFile(t, filepath.Join(wd, ".agents", "plugins", "kit", "agents", "helper.md"),
		"---\nname: helper\ndescription: x\n---\n# cuerpo\n")
	writeFile(t, filepath.Join(wd, ".agents", "plugins", "kit", "skills", "assist", "SKILL.md"),
		"---\nname: assist\ndescription: x\n---\n# cuerpo\n")
	s := &Scanner{
		Key: scanKey(t),
		Sources: []defsource.Source{
			{Harness: "antigravity", Kind: defsource.KindAgent, Scope: defsource.ScopeProject, Path: ".agents/plugins", Origin: defsource.OriginDefault},
			{Harness: "antigravity", Kind: defsource.KindSkill, Scope: defsource.ScopeProject, Path: ".agents/plugins", Origin: defsource.OriginDefault},
		},
		WorkDirs: []string{wd},
	}
	occs, err := s.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(occs) != 2 {
		t.Fatalf("occurrences = %d, want 2: %+v", len(occs), occs)
	}
	for _, o := range occs {
		if o.Project != "Dondo" || o.Scope != "project" {
			t.Errorf("project/scope = %q/%q, want Dondo/project (%+v)", o.Project, o.Scope, o)
		}
		if o.Kind == defsource.KindSkill && o.Name != "kit:assist" {
			t.Errorf("plugin skill name = %q, want kit:assist", o.Name)
		}
	}
}
