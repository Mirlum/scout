package agentloc

import (
	"strings"
	"testing"
)

func TestShortSessionID(t *testing.T) {
	cases := []struct{ in, want string }{
		// Legacy format (3 segments) and NEW (2 segments, Assignment 7/I1):
		// the short ID always comes from the LAST segment after ':'.
		{"opencode:opencode.db:ses_dbfe63755ffeLbQHtfB3f5Fi3a", "5Fi3a"},
		{"opencode:ses_dbfe63755ffeLbQHtfB3f5Fi3a", "5Fi3a"},
		{"claude-code:abc/ses-abc123.jsonl:a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d", "b7c8d"},
		{"claude-code:a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d", "b7c8d"},
		{"claude-code:c3d4e5f6-a7b8-4c3d-8e4f-5a6b7c8d9e0a/2c8e4d55", "e4d55"}, // subagent I3
		{"opencode:opencode.db:ab", "ab"},                                      // shorter than the limit: intact
		{"opencode:ab", "ab"},
		{"sin-dos-puntos", "untos"}, // anomalous form: the last 5 runes
	}
	for _, c := range cases {
		if got := ShortSessionID(c.in); got != c.want {
			t.Errorf("ShortSessionID(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestBasename(t *testing.T) {
	cases := []struct{ in, want string }{
		{"C:/Users/<REDACTADO>/project-alpha", "project-alpha"}, // forward-slashes O1
		{`C:\Users\<REDACTADO>\project-beta`, "project-beta"},   // backslashes Windows
		{"/home/dev/CLIENTES/proyecto-demo", "proyecto-demo"},
		{"", ""},
		{"  ", ""},
	}
	for _, c := range cases {
		if got := Basename(c.in); got != c.want {
			t.Errorf("Basename(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDisplay(t *testing.T) {
	if got, want := Display("C:/Users/dev/mi-proyecto", "opencode:opencode.db:ses_xxxxxxLbQHtfB3f5F"), "mi-proyecto B3f5F"; got != want {
		t.Errorf("Display = %q, want %q", got, want)
	}
	// No known path (e.g. cwd absent in the JSONL): only the short ID —
	// NEVER a path reconstructed from the slug (R5/H4).
	if got, want := Display("", "claude-code:abc/s.jsonl:abc123def456"), "ef456"; got != want {
		t.Errorf("Display(no path) = %q, want %q", got, want)
	}
}

func TestSessionLabel(t *testing.T) {
	const id = "opencode:opencode.db:ses_xxxxxxLbQHtfB3f5F"
	// v1.17 (owner decision): the session comes FIRST (the session launches
	// the agent) and the short ID is ALWAYS LAST, separated by " - ".
	if got, want := SessionLabel("C:/Users/dev/mi-proyecto", id, "reviewer"), "mi-proyecto · reviewer - B3f5F"; got != want {
		t.Errorf("SessionLabel = %q, want %q", got, want)
	}
	// No agent → "<project> - <short-id>" (graceful degradation, no "·").
	if got, want := SessionLabel("C:/Users/dev/mi-proyecto", id, ""), "mi-proyecto - B3f5F"; got != want {
		t.Errorf("SessionLabel(no agent) = %q, want %q", got, want)
	}
	// No known path → only the short ID (never a reconstructed path, R5/H4),
	// agent or not.
	if got, want := SessionLabel("", id, "general"), "B3f5F"; got != want {
		t.Errorf("SessionLabel(no path) = %q, want %q", got, want)
	}
}

// TestRowLabel: the opencode convention "<project> · <agent> - <short-id>"
// applied to EVERY harness — the project folder is the session token even
// when a (long) LOCAL-ONLY title exists; the title is only a fallback when no
// project path is known; the agent token is the agent name or a verified
// subagent display name; the short id is ALWAYS last after " - ".
func TestRowLabel(t *testing.T) {
	const id = "opencode:opencode.db:ses_xxxxxxLbQHtfB3f5F"
	// Project + title + agent: the PROJECT wins as session token (a long
	// title never hides the agent/short id); matches opencode's
	// "managent · manager - v55Zi".
	if got, want := RowLabel("Creating Visual Pilates Webpage", "C:/Users/dev/pilates", id, "reviewer"),
		"pilates · reviewer - B3f5F"; got != want {
		t.Errorf("RowLabel(project+agent) = %q, want %q", got, want)
	}
	// No title + subagent name (LOCAL-ONLY) → same convention.
	if got, want := RowLabel("", "C:/Users/dev/pilates", "antigravity:e49efef9-dadd-454a-94dc-1e1876ce63b7", "Contact Page UI Designer"),
		"pilates · Contact Page UI Designer - e63b7"; got != want {
		t.Errorf("RowLabel(dir+subagent) = %q, want %q", got, want)
	}
	// No title, no agent → "<project> - <short-id>" (v1.17 degradation).
	if got, want := RowLabel("", "C:/Users/dev/mi-proyecto", id, ""), "mi-proyecto - B3f5F"; got != want {
		t.Errorf("RowLabel(no agent) = %q, want %q", got, want)
	}
	// Project known → title is NOT the session token (fallback only).
	if got, want := RowLabel("Refactoring Main Menu", "C:/Users/dev/mi-proyecto", id, ""), "mi-proyecto - B3f5F"; got != want {
		t.Errorf("RowLabel(title ignored when project known) = %q, want %q", got, want)
	}
	// No project path: title is the fallback session token.
	if got, want := RowLabel("Refactoring Main Menu", "", id, ""), "Refactoring Main Menu - B3f5F"; got != want {
		t.Errorf("RowLabel(title fallback) = %q, want %q", got, want)
	}
	// No session token (no project AND no title) → "" (caller degrades; never
	// a reconstructed path, R5).
	if got := RowLabel("", "", id, "general"); got != "" {
		t.Errorf("RowLabel(no session) = %q, want empty", got)
	}
}

func TestShortHome(t *testing.T) {
	home := `C:\Users\dev`
	d := "C:/Users/dev/proyectos/mi-proyecto"
	if got, want := ShortHome(d, home), "~/proyectos/mi-proyecto"; got != want {
		t.Errorf("ShortHome = %q, want %q", got, want)
	}
	if got, want := ShortHome("C:/Users/dev", home), "~"; got != want {
		t.Errorf("ShortHome(home) = %q, want %q", got, want)
	}
	// Outside the home: unchanged (no invented ~).
	if got, want := ShortHome("D:/otro/proyecto", home), "D:/otro/proyecto"; got != want {
		t.Errorf("ShortHome(outside) = %q, want %q", got, want)
	}
	// POSIX.
	if got, want := ShortHome("/home/dev/p/x", "/home/dev"), "~/p/x"; got != want {
		t.Errorf("ShortHome(posix) = %q, want %q", got, want)
	}
	if got, want := ShortHome("", "/home/dev"), ""; got != want {
		t.Errorf("ShortHome(empty) = %q, want %q", got, want)
	}
	// The home separator does not leak: "C:/Users/devX" is NOT under the home.
	got := ShortHome("C:/Users/devX/p", home)
	if strings.HasPrefix(got, "~") {
		t.Errorf("ShortHome false prefix = %q (must not use ~)", got)
	}
}
