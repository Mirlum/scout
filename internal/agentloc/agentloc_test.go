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
