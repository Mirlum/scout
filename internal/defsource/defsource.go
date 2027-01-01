// Package defsource implements the INDEPENDENT routes file for definition
// discovery (spec «descubrimiento de definiciones» v0.1, §4.2 — adopted with
// the owner's adjustments, v1.18): the `sources.toml` in <configdir>
// (~/.config/scout) is the ONLY perimeter scout reads definition files from.
//
// Design rules materialized here (the owner's prescription):
//
//   - ONE independent file: changing WHERE definitions are searched touches
//     ONLY sources.toml (the same philosophy as status_layout.go for the
//     table aspect). It is NOT part of scout.toml: the routes have their own
//     lifecycle (add/list/remove via the CLI, spec §8).
//   - The known installation paths of the harnesses scout observes
//     (opencode, claude-code, hermes) are DECLARED BY DEFAULT: the first time
//     the file is read and it does not exist, it is seeded with those paths so
//     the user starts from a working, editable baseline (never a silent
//     empty perimeter — the defaults are VISIBLE and removable).
//   - Read-only perimeter: scout NEVER reads a folder that is not declared
//     here (or is not a session workdir already known). No whole-disk scan
//     (the optional deep scan of spec §4.3 is a LATER phase, opt-in).
//   - Privacy: the cleartext paths live ONLY in this local file and in the
//     local tables (the same LOCAL-ONLY rule as agent_locations, §6.2/v1.6);
//     towards --json/export the path_policy governs (paths only with
//     --with-paths). The FILE itself is local (configdir), never synced.
//
// The file is strict like scout.toml (D8): a present-but-invalid file is a
// CLEAR error; a missing file is seeded with the defaults (not an error).
package defsource

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mirlum/scout/internal/paths"
)

// FileName is the name of the routes file inside <configdir> (the user asked
// it to be an INDEPENDENT file, not a section of scout.toml).
const FileName = "sources.toml"

// Kind is the type of definition a source holds (spec §2: the initial types).
type Kind string

const (
	KindAgent       Kind = "agent"       // sub-agent of a harness (opencode .opencode/agent/*.md)
	KindSkill       Kind = "skill"       // skill (folder with SKILL.md)
	KindInstruction Kind = "instruction" // project instructions (AGENTS.md/CLAUDE.md) — existence only
	KindMCP         Kind = "mcp"         // MCP configuration (server names + transport; NEVER credentials)
)

// Kinds is the canonical order of the types (presentation).
var Kinds = []Kind{KindAgent, KindSkill, KindInstruction, KindMCP}

// Scope is where the source lives.
type Scope string

const (
	ScopeGlobal   Scope = "global"   // the harness global config (~/.config/opencode/agent)
	ScopeProject  Scope = "project"  // relative to EACH session workdir (<workdir>/.opencode/agent)
	ScopeDeclared Scope = "declared" // a folder the user declared (an absolute/relative path, e.g. ND)
)

// Origin is how the source entered the file.
type Origin string

const (
	OriginDefault  Origin = "default"  // seeded known installation path
	OriginDeclared Origin = "declared" // added by the user (`scout sources add`)
)

// Source is ONE declared search root: a folder where a kind of definition
// lives, scoped global (the harness config), project (relative to each
// session workdir) or declared (a folder the user pointed at).
type Source struct {
	Harness string `toml:"harness"` // "opencode" | "claude-code" | "hermes" | "" (declared, harness-agnostic)
	Kind    Kind   `toml:"kind"`    // agent | skill | instruction | mcp
	Scope   Scope  `toml:"scope"`   // global | project | declared
	Path    string `toml:"path"`    // may contain ~ ; project paths are RELATIVE (resolved per workdir)

	// Origin is NOT serialized: it is derived (a path equal to a default →
	// default; otherwise declared). Kept out of the TOML to avoid drift.
	Origin Origin `toml:"-"`
}

// File is the loaded sources.toml: the list of sources + the path it lives at.
type File struct {
	Sources []Source `toml:"source"`

	path string // the sources.toml location (<configdir>/sources.toml)
}

// Path returns the location of the routes file.
func (f *File) Path() string { return f.path }

// Defaults returns the known installation paths of the harnesses scout
// observes, DECLARED BY DEFAULT (the owner's prescription). They are seeded
// into sources.toml on first use and are editable/removable like any other
// source. [A VERIFICAR] marks the conventions not yet checked against a real
// install of each harness (spec P4): opencode is VERIFIED on this host
// (.opencode/agent + .opencode/skills, global + project); claude-code and
// hermes are documentary until a real capture.
func Defaults() []Source {
	return []Source{
		// --- opencode (VERIFIED on this host: ND and managent) ---
		{Harness: "opencode", Kind: KindAgent, Scope: ScopeGlobal, Path: "~/.config/opencode/agent"},
		{Harness: "opencode", Kind: KindSkill, Scope: ScopeGlobal, Path: "~/.config/opencode/skills"},
		{Harness: "opencode", Kind: KindAgent, Scope: ScopeProject, Path: ".opencode/agent"},
		{Harness: "opencode", Kind: KindSkill, Scope: ScopeProject, Path: ".opencode/skills"},
		// --- claude-code (documentary conventions; [A VERIFICAR] P4) ---
		{Harness: "claude-code", Kind: KindAgent, Scope: ScopeGlobal, Path: "~/.claude/agents"},
		{Harness: "claude-code", Kind: KindSkill, Scope: ScopeGlobal, Path: "~/.claude/skills"},
		{Harness: "claude-code", Kind: KindAgent, Scope: ScopeProject, Path: ".claude/agents"},
		{Harness: "claude-code", Kind: KindSkill, Scope: ScopeProject, Path: ".claude/skills"},
		// --- hermes (placeholder manifest §2.3: no verified convention yet) ---
		// --- antigravity (VERIFIED on this host 2026-12-30: project Dondo
		// defines .agents/agents/dondo-code-reviewer.md and
		// .agents/skills/dondo-code-review/SKILL.md; docs match: workspace
		// `.agents/` and personal `~/.gemini/config/`, plus the cross-tool
		// `~/.agents/skills/` location). Agent scanning also accepts the
		// documented `<name>/agent.md` folder form (scanner.go). ---
		{Harness: "antigravity", Kind: KindAgent, Scope: ScopeGlobal, Path: "~/.gemini/config/agents"},
		{Harness: "antigravity", Kind: KindSkill, Scope: ScopeGlobal, Path: "~/.gemini/config/skills"},
		{Harness: "antigravity", Kind: KindSkill, Scope: ScopeGlobal, Path: "~/.agents/skills"},
		// Antigravity plugins bundle agents/skills too (docs §plugins;
		// VERIFIED on this host 2026-12-30: ~/.gemini/config/plugins/
		// code-review-kit/{plugin.json,agents/code-reviewer.md,
		// skills/code-review/SKILL.md}). The scanner walks
		// <plugins>/<plugin-folder>/{agents,skills}/ (plugin skills are named
		// "<plugin>:<skill>" like Antigravity does).
		{Harness: "antigravity", Kind: KindAgent, Scope: ScopeGlobal, Path: "~/.gemini/config/plugins"},
		{Harness: "antigravity", Kind: KindSkill, Scope: ScopeGlobal, Path: "~/.gemini/config/plugins"},
		{Harness: "antigravity", Kind: KindAgent, Scope: ScopeProject, Path: ".agents/agents"},
		{Harness: "antigravity", Kind: KindSkill, Scope: ScopeProject, Path: ".agents/skills"},
		{Harness: "antigravity", Kind: KindAgent, Scope: ScopeProject, Path: ".agents/plugins"},
		{Harness: "antigravity", Kind: KindSkill, Scope: ScopeProject, Path: ".agents/plugins"},
		// --- codex (OpenAI Codex CLI 0.180; verified in the container
		// 2026-12-31: custom agents are TOML files under .codex/agents/ and
		// skills are SKILL.md folders under .codex/skills/; the shared
		// cross-tool .agents/skills/ and ~/.agents/skills/ locations are
		// already declared above under antigravity — the scanner dedupes the
		// same physical path, so they are not repeated here). ---
		{Harness: "codex", Kind: KindAgent, Scope: ScopeGlobal, Path: "~/.codex/agents"},
		{Harness: "codex", Kind: KindAgent, Scope: ScopeProject, Path: ".codex/agents"},
		{Harness: "codex", Kind: KindSkill, Scope: ScopeGlobal, Path: "~/.codex/skills"},
		{Harness: "codex", Kind: KindSkill, Scope: ScopeProject, Path: ".codex/skills"},
	}
}

// Load reads <configdir>/sources.toml. A MISSING file is SEEDED with the
// defaults and SAVED (so the perimeter is visible and editable from day one);
// a PRESENT but invalid file is a CLEAR error (D8: never silent defaults for
// the perimeter). The returned File carries the resolved sources.
func Load(configDir string) (*File, error) {
	if strings.TrimSpace(configDir) == "" {
		return nil, fmt.Errorf("defsource: empty configdir")
	}
	p := filepath.Join(configDir, FileName)
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			// Seed: the known installation paths, declared by default.
			f := &File{Sources: Defaults(), path: p}
			f.markOrigins()
			if err := f.Save(); err != nil {
				return nil, err
			}
			return f, nil
		}
		return nil, fmt.Errorf("defsource: reading %s: %w", p, err)
	}
	var f File
	if _, err := toml.Decode(string(b), &f); err != nil {
		return nil, fmt.Errorf("defsource: invalid %s: %w", p, err)
	}
	f.path = p
	if err := f.validate(); err != nil {
		return nil, fmt.Errorf("defsource: %s: %w", p, err)
	}
	f.markOrigins()
	return &f, nil
}

// Save writes the sources back to sources.toml (deterministic order: by
// harness, kind, scope, path — the file is hand-editable and diff-friendly).
func (f *File) Save() error {
	if f.path == "" {
		return fmt.Errorf("defsource: no path to save to")
	}
	src := f.clone()
	sort.SliceStable(src.Sources, func(i, j int) bool { return sourceLess(src.Sources[i], src.Sources[j]) })
	var buf strings.Builder
	buf.WriteString("# sources.toml — scout ONLY reads the definition files declared here\n")
	buf.WriteString("# (spec «descubrimiento de definiciones» v0.1, §4.2 — adopted v1.18).\n")
	buf.WriteString("# Perimeter: global (harness config), project (relative to each session\n")
	buf.WriteString("# workdir) or declared (a folder you pointed at). Removing a source here\n")
	buf.WriteString("# does NOT delete anything on disk; it stops being audited.\n")
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(src); err != nil {
		return fmt.Errorf("defsource: encoding sources: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return fmt.Errorf("defsource: creating configdir: %w", err)
	}
	if err := os.WriteFile(f.path, []byte(buf.String()), 0o600); err != nil {
		return fmt.Errorf("defsource: writing %s: %w", f.path, err)
	}
	return nil
}

// Add appends a user-declared source (the `scout sources add` path). A source
// equal to an existing one (harness+kind+scope+path) is NOT duplicated.
func (f *File) Add(s Source) error {
	if err := validateSource(s); err != nil {
		return err
	}
	s.Origin = OriginDeclared
	for _, e := range f.Sources {
		if sameSource(e, s) {
			return nil // idempotent
		}
	}
	f.Sources = append(f.Sources, s)
	f.markOrigins()
	return f.Save()
}

// Remove deletes the source matching (harness, kind, scope, path). It removes
// NOTHING on disk (RN-02/RN-13): the occurrences already scanned stop being
// refreshed and are marked «fuente retirada» by the scanner (spec §4.2).
func (f *File) Remove(harness string, kind Kind, scope Scope, path string) (bool, error) {
	out := f.Sources[:0]
	removed := false
	for _, e := range f.Sources {
		if e.Harness == harness && e.Kind == kind && e.Scope == scope && e.Path == path {
			removed = true
			continue
		}
		out = append(out, e)
	}
	f.Sources = out
	if removed {
		f.markOrigins()
		if err := f.Save(); err != nil {
			return false, err
		}
	}
	return removed, nil
}

// Resolve expands the ~ (and env vars) of a source path via paths.Expand
// (§2.0). Project-scope paths are RELATIVE: they are resolved by the scanner
// against each session workdir, NOT here (Resolve of a project source is only
// meaningful with a base, see ResolveAt).
func Resolve(p string) (string, error) {
	return paths.Expand(p)
}

// ResolveAt resolves a source path against a base directory: global and
// declared sources resolve on their own (absolute after ~ expansion); project
// sources join the base (the session workdir). Returns the absolute path or
// an error when the expansion fails.
func ResolveAt(s Source, base string) (string, error) {
	p, err := paths.Expand(s.Path)
	if err != nil {
		return "", err
	}
	if s.Scope == ScopeProject {
		if strings.TrimSpace(base) == "" {
			return "", fmt.Errorf("defsource: project source %q needs a base workdir", s.Path)
		}
		if filepath.IsAbs(p) {
			return p, nil // an absolute project path is honored as-is
		}
		return filepath.Join(base, p), nil
	}
	if !filepath.IsAbs(p) {
		// A declared/global relative path without ~ is resolved against the
		// configdir's parent? NO — against the current working directory is
		// surprising; require an absolute or ~ path for non-project sources.
		return "", fmt.Errorf("defsource: source %q must be absolute or start with ~ (scope %s)", s.Path, s.Scope)
	}
	return p, nil
}

// validate checks the whole file (strict: D8).
func (f *File) validate() error {
	seen := map[string]bool{}
	for i, s := range f.Sources {
		if err := validateSource(s); err != nil {
			return fmt.Errorf("source[%d]: %w", i, err)
		}
		k := sourceKey(s)
		if seen[k] {
			return fmt.Errorf("duplicate source %q (%s/%s)", s.Path, s.Harness, s.Kind)
		}
		seen[k] = true
	}
	return nil
}

func validateSource(s Source) error {
	if strings.TrimSpace(s.Path) == "" {
		return fmt.Errorf("empty path")
	}
	switch s.Kind {
	case KindAgent, KindSkill, KindInstruction, KindMCP:
	default:
		return fmt.Errorf("unknown kind %q (agent|skill|instruction|mcp)", s.Kind)
	}
	switch s.Scope {
	case ScopeGlobal, ScopeProject, ScopeDeclared:
	default:
		return fmt.Errorf("unknown scope %q (global|project|declared)", s.Scope)
	}
	if s.Scope != ScopeDeclared && strings.TrimSpace(s.Harness) == "" {
		return fmt.Errorf("scope %q needs a harness", s.Scope)
	}
	return nil
}

// markOrigins derives the Origin of each source (default if its path equals a
// seeded default, otherwise declared). Origin is presentation only (not
// serialized): a default the user edits in place stays a default.
func (f *File) markOrigins() {
	def := map[string]bool{}
	for _, d := range Defaults() {
		def[sourceKey(d)] = true
	}
	for i := range f.Sources {
		if def[sourceKey(f.Sources[i])] {
			f.Sources[i].Origin = OriginDefault
		} else {
			f.Sources[i].Origin = OriginDeclared
		}
	}
}

func sourceKey(s Source) string {
	return strings.ToLower(strings.TrimSpace(s.Harness)) + "|" + string(s.Kind) + "|" + string(s.Scope) + "|" + strings.ToLower(strings.ReplaceAll(s.Path, "\\", "/"))
}

func sameSource(a, b Source) bool { return sourceKey(a) == sourceKey(b) }

func sourceLess(a, b Source) bool {
	ka, kb := a.Harness+string(a.Kind)+string(a.Scope), b.Harness+string(b.Kind)+string(b.Scope)
	if ka != kb {
		return ka < kb
	}
	return a.Path < b.Path
}

// clone returns a copy without the unexported path (for encoding).
func (f *File) clone() *File {
	out := &File{Sources: append([]Source(nil), f.Sources...)}
	for i := range out.Sources {
		out.Sources[i].Origin = "" // Origin is not serialized
	}
	return out
}
