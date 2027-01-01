package definitions

// Scanner: walks the DECLARED sources (defsource) and discovers the physical
// occurrences of agent/skill definitions. It is READ-ONLY (RN-02: it never
// writes to the scanned folders) and SAFE (the content is untrusted data: only
// the frontmatter is parsed, only the fingerprint is kept — RN-03/§5.2).
//
// Detection per kind (the REAL opencode convention, verified on this host):
//
//   - agent: each top-level *.md in the source folder is ONE agent. The NAME
//     is the FILE NAME (without extension: reviewer.md → "reviewer"); the
//     frontmatter carries the metadata (description/model/mode), NOT the name.
//   - skill: each immediate subfolder holding a skill.md / SKILL.md (case-
//     insensitive) is ONE skill. The NAME comes from the frontmatter `name`
//     (fallback: the folder name); the fingerprint covers the whole folder.
//
// A source that cannot be read (permissions, missing) yields NO occurrences and
// NEVER stops the scan (RN-06 honesty: the gap is visible in doctor, not a
// crash). In this subset only VALID definitions (ReadStatus ok) become
// occurrences; the candidate/unreadable/too_large classification and the user
// confirmation flow are a later refinement (spec RF-D.04/D.15).

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mirlum/scout/internal/defsource"
	"github.com/mirlum/scout/internal/redact"
)

// Occurrence is ONE discovered physical copy of a definition (the
// definition_occurrences row, spec §7). Path/SourcePath are LOCAL-ONLY cleartext
// (they never travel; the canary sanctions them). The fingerprint enables
// change/move detection (spec 6.1).
type Occurrence struct {
	Kind        defsource.Kind
	Name        string // logical identity with Kind (RN-09)
	Path        string // LOCAL-ONLY cleartext path of the file (agent) or folder (skill)
	Harness     string
	Scope       string
	Project     string // LOCAL-ONLY display label of the project/source it belongs to (the status sections group by it)
	SourcePath  string // LOCAL-ONLY: the declared source it was found under
	Fingerprint string // local HMAC (hash.key)
	SizeBytes   int64
	MtimeMS     int64
	Certainty   string // alta | media (spec §2)
	ReadStatus  ReadStatus
}

// resolvedRoot is a concrete folder to walk + the project label it belongs to
// (the scanner knows the workdir reliably for project-scope sources).
type resolvedRoot struct {
	path    string
	project string
}

// Scanner discovers definitions from the declared sources + the known project
// workdirs (for project-scope sources). Key is required (the fingerprint is a
// local HMAC, §6.2).
type Scanner struct {
	Key      *redact.Key
	Sources  []defsource.Source
	WorkDirs []string // session workdirs; project-scope sources resolve against each
}

// Scan walks the sources and returns the discovered occurrences (deterministic
// order: by source, then by path). A nil Key is a clear error; a source that
// cannot be read yields no occurrences (it never stops the scan).
func (s *Scanner) Scan() ([]Occurrence, error) {
	if s.Key == nil {
		return nil, fmt.Errorf("definitions: scanner requires a local key (§6.2)")
	}
	var out []Occurrence
	seen := map[string]bool{}
	for _, src := range s.Sources {
		for _, root := range s.resolveRoots(src) {
			certainty := certaintyOf(src)
			var occs []Occurrence
			pluginRoot := isPluginRoot(src.Path)
			switch src.Kind {
			case defsource.KindAgent:
				if pluginRoot {
					occs = s.scanPluginAgents(src, root, certainty)
				} else {
					occs = s.scanAgents(src, root, certainty)
				}
			case defsource.KindSkill:
				if pluginRoot {
					occs = s.scanPluginSkills(src, root, certainty)
				} else {
					occs = s.scanSkills(src, root, certainty)
				}
			}
			for _, o := range occs {
				k := string(o.Kind) + "|" + o.Name + "|" + o.Path
				if seen[k] {
					continue // the same definition in the same path: once
				}
				seen[k] = true
				out = append(out, o)
			}
		}
	}
	return out, nil
}

// resolveRoots turns a source into the concrete folders to walk + their project
// label: project-scope sources resolve against EACH workdir (project = the
// workdir basename); declared resolve on their own (project = the folder before
// the harness convention, e.g. ND); global resolve on their own (project =
// "global"). A source whose folder does not exist yields no roots (not an
// error: the folder is simply not there).
func (s *Scanner) resolveRoots(src defsource.Source) []resolvedRoot {
	var roots []resolvedRoot
	if src.Scope == defsource.ScopeProject {
		for _, wd := range s.WorkDirs {
			p, err := defsource.ResolveAt(src, wd)
			if err != nil || !isDir(p) {
				continue
			}
			roots = append(roots, resolvedRoot{path: p, project: baseName(wd)})
		}
		return roots
	}
	p, err := defsource.ResolveAt(src, "")
	if err != nil || !isDir(p) {
		return nil
	}
	proj := "global"
	if src.Scope == defsource.ScopeDeclared {
		proj = declaredProjectLabel(p)
	}
	return []resolvedRoot{{path: p, project: proj}}
}

// declaredProjectLabel derives the project label of a declared root: the folder
// before the harness convention (.../ND/.opencode/agent → "ND"), or the root
// basename when it does not follow the convention.
func declaredProjectLabel(root string) string {
	r := filepath.ToSlash(root)
	for _, conv := range []string{"/.opencode/agent", "/.opencode/skills", "/.claude/agents", "/.claude/skills", "/.agents/agents", "/.agents/skills", "/.codex/agents", "/.codex/skills"} {
		if i := strings.Index(r, conv); i > 0 {
			return path.Base(r[:i])
		}
	}
	return path.Base(r)
}

// baseName returns the last path component (forward slashes, O1).
func baseName(p string) string {
	return path.Base(filepath.ToSlash(p))
}

// codexAgentDef is the metadata read from a Codex custom agent TOML
// (.codex/agents/<name>.toml; verified Codex 0.180 strings 2026-12-31:
// name/description/developer_instructions). ONLY name/description are read as
// metadata; developer_instructions (the prompt body) is NEVER stored — the
// fingerprint covers the whole file like any other definition (RN-03).
type codexAgentDef struct {
	Name        string `toml:"name"`
	Description string `toml:"description"`
}

// scanAgents discovers the agents of an agent folder: each top-level *.md is one
// agent; the name is the FILE NAME (the opencode convention — verified on this
// host: the frontmatter carries description/mode/model, NOT the name).
// Antigravity (verified on this host 2026-12-30: .agents/agents/
// dondo-code-reviewer.md) names the agent in the frontmatter `name` (required):
// for antigravity sources that field wins, with the file/folder name as
// fallback; the documented `<name>/agent.md` immediate-subfolder form is also
// recognized there (scan is one level deep, matching Antigravity's own rule).
// Codex (verified in the container 2026-12-31, Codex CLI 0.180): custom agents
// are TOML files under .codex/agents/ (name/description/developer_instructions)
// — `name` is the identity; developer_instructions is never stored. Markdown
// is still accepted in codex agent folders.
func (s *Scanner) scanAgents(src defsource.Source, root resolvedRoot, certainty string) []Occurrence {
	entries, err := os.ReadDir(root.path)
	if err != nil {
		return nil // unreadable source: no occurrences, the scan continues (RN-06)
	}
	antigravity := strings.EqualFold(src.Harness, "antigravity")
	codex := strings.EqualFold(src.Harness, "codex")
	var out []Occurrence
	addOcc := func(p, name string, data []byte, st os.FileInfo) {
		out = append(out, Occurrence{
			Kind:        defsource.KindAgent,
			Name:        name,
			Path:        filepath.ToSlash(p),
			Harness:     src.Harness,
			Scope:       string(src.Scope),
			Project:     root.project,
			SourcePath:  filepath.ToSlash(src.Path),
			Fingerprint: FingerprintData(s.Key, data),
			SizeBytes:   int64(len(data)),
			MtimeMS:     mtimeOf(st),
			Certainty:   certainty,
			ReadStatus:  ReadOK,
		})
	}
	addMarkdown := func(p string, st os.FileInfo, fallback string) {
		data, ok := readCapped(p)
		if !ok {
			return // too large / unreadable: skipped in this subset
		}
		fields, status := ParseFrontmatter(data)
		if status != ReadOK {
			return // candidate/unreadable: the confirmation flow is a later refinement
		}
		name := fallback
		if antigravity && strings.TrimSpace(fields["name"]) != "" {
			name = strings.TrimSpace(fields["name"])
		}
		if name == "" {
			return
		}
		addOcc(p, name, data, st)
	}
	addToml := func(p string, st os.FileInfo, fallback string) {
		data, ok := readCapped(p)
		if !ok || isBinary(data) {
			return
		}
		var def codexAgentDef
		if _, derr := toml.Decode(string(data), &def); derr != nil {
			return // malformed TOML: candidate/unreadable (later refinement)
		}
		name := strings.TrimSpace(def.Name)
		if name == "" {
			name = fallback
		}
		if name == "" || (strings.TrimSpace(def.Name) == "" && strings.TrimSpace(def.Description) == "") {
			return
		}
		addOcc(p, name, data, st)
	}
	for _, e := range entries {
		if e.IsDir() {
			if !antigravity {
				continue
			}
			// Antigravity folder form: agents/<name>/agent.md (one level deep).
			p := filepath.Join(root.path, e.Name(), "agent.md")
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				addMarkdown(p, st, e.Name())
			}
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if isMarkdown(e.Name()) {
			st, _ := e.Info()
			addMarkdown(filepath.Join(root.path, e.Name()), st, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
			continue
		}
		if codex && ext == ".toml" {
			st, _ := e.Info()
			addToml(filepath.Join(root.path, e.Name()), st, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
		}
	}
	return out
}

// isPluginRoot reports whether a source path points at a plugins CONTAINER
// (Antigravity plugin bundles; verified on this host 2026-12-30):
//
//	<plugins>/<plugin-folder>/plugin.json
//	<plugins>/<plugin-folder>/agents/<name>.md (or <name>/agent.md)
//	<plugins>/<plugin-folder>/skills/<skill>/SKILL.md
//
// The container is scanned one level down into each plugin's agents/ or
// skills/ folder (the same one-level rule Antigravity applies inside a plugin).
func isPluginRoot(srcPath string) bool {
	r := strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(srcPath)), "/")
	return path.Base(r) == "plugins"
}

// scanPluginAgents discovers the agents bundled in each plugin folder under a
// plugins container (<plugin>/agents/*.md, one level deep).
func (s *Scanner) scanPluginAgents(src defsource.Source, root resolvedRoot, certainty string) []Occurrence {
	entries, err := os.ReadDir(root.path)
	if err != nil {
		return nil
	}
	var out []Occurrence
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		agentsDir := filepath.Join(root.path, e.Name(), "agents")
		if !isDir(agentsDir) {
			continue
		}
		sub := root
		sub.path = agentsDir
		out = append(out, s.scanAgents(src, sub, certainty)...)
	}
	return out
}

// scanPluginSkills discovers the skills bundled in each plugin folder under a
// plugins container (<plugin>/skills/<skill>/SKILL.md). Antigravity exposes
// plugin skills as "<plugin>:<skill>" so they never collide with the user's
// own skills; the occurrence keeps that name (and its real path).
func (s *Scanner) scanPluginSkills(src defsource.Source, root resolvedRoot, certainty string) []Occurrence {
	entries, err := os.ReadDir(root.path)
	if err != nil {
		return nil
	}
	var out []Occurrence
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		skillsDir := filepath.Join(root.path, e.Name(), "skills")
		if !isDir(skillsDir) {
			continue
		}
		sub := root
		sub.path = skillsDir
		for _, o := range s.scanSkills(src, sub, certainty) {
			if strings.EqualFold(src.Harness, "antigravity") {
				o.Name = e.Name() + ":" + o.Name
			}
			out = append(out, o)
		}
	}
	return out
}

// scanSkills discovers the skills of a skills folder: each immediate subfolder
// holding a skill.md / SKILL.md (case-insensitive) is one skill. The name comes
// from the frontmatter `name` (fallback: the folder name); the fingerprint
// covers the whole folder (spec §6.2).
func (s *Scanner) scanSkills(src defsource.Source, root resolvedRoot, certainty string) []Occurrence {
	entries, err := os.ReadDir(root.path)
	if err != nil {
		return nil
	}
	var out []Occurrence
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		skillDir := filepath.Join(root.path, e.Name())
		skillFile := findSkillFile(skillDir)
		if skillFile == "" {
			continue // no skill.md/SKILL.md: not a skill folder
		}
		data, ok := readCapped(skillFile)
		if !ok {
			continue
		}
		fields, status := ParseFrontmatter(data)
		if status != ReadOK {
			continue
		}
		name := fields["name"]
		if name == "" {
			name = e.Name() // fallback: the folder name
		}
		st, _ := e.Info()
		fp, ferr := FolderFingerprint(s.Key, skillDir)
		if ferr != nil {
			continue // unreadable folder: skipped (RN-06)
		}
		out = append(out, Occurrence{
			Kind:        defsource.KindSkill,
			Name:        name,
			Path:        filepath.ToSlash(skillDir),
			Harness:     src.Harness,
			Scope:       string(src.Scope),
			Project:     root.project,
			SourcePath:  filepath.ToSlash(src.Path),
			Fingerprint: fp,
			SizeBytes:   int64(len(data)),
			MtimeMS:     mtimeOf(st),
			Certainty:   certainty,
			ReadStatus:  ReadOK,
		})
	}
	return out
}

// findSkillFile returns the path of the skill.md / SKILL.md (case-insensitive)
// inside dir, or "" if there is none.
func findSkillFile(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(e.Name(), "skill.md") {
			return filepath.Join(dir, e.Name())
		}
	}
	return ""
}

// certaintyOf: a CONVENTIONAL source (a known harness installation path, the
// defaults) is recognized with HIGH certainty; a user-DECLARED root is OUTSIDE
// the known convention → MEDIUM (spec §2: ruta_convencional alta,
// fuera_de_convencion media). The malformed→candidato case is a later
// refinement (RF-D.04).
func certaintyOf(src defsource.Source) string {
	if src.Origin == defsource.OriginDefault {
		return "alta"
	}
	return "media"
}

func isMarkdown(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".md")
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// readCapped reads a file up to MaxFileBytes+1; ok=false when it is larger
// (too_large) or unreadable (the caller skips it in this subset).
func readCapped(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil || len(data) > MaxFileBytes {
		return nil, false
	}
	return data, true
}

func mtimeOf(st os.FileInfo) int64 {
	if st == nil {
		return 0
	}
	return st.ModTime().UnixMilli()
}
