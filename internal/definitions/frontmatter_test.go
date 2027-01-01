package definitions

import (
	"strings"
	"testing"
)

func TestParseFrontmatterValid(t *testing.T) {
	data := []byte("---\nname: reviewer\ndescription: Revisa el código\nmode: subagent\n---\n# Cuerpo que NUNCA se parsea\n")
	fields, status := ParseFrontmatter(data)
	if status != ReadOK {
		t.Fatalf("status = %q, want ok", status)
	}
	if fields["name"] != "reviewer" || fields["description"] != "Revisa el código" || fields["mode"] != "subagent" {
		t.Fatalf("fields = %v", fields)
	}
	// The body is NEVER extracted (RN-03: only the frontmatter).
	for _, v := range fields {
		if strings.Contains(v, "Cuerpo") {
			t.Fatalf("the body leaked into the fields: %v", fields)
		}
	}
}

func TestParseFrontmatterQuotesAndCRLF(t *testing.T) {
	data := []byte("---\r\nname: \"reviewer\"\r\ndescription: 'hola'\r\n---\r\n")
	fields, status := ParseFrontmatter(data)
	if status != ReadOK {
		t.Fatalf("status = %q, want ok", status)
	}
	if fields["name"] != "reviewer" || fields["description"] != "hola" {
		t.Fatalf("quotes not stripped / CRLF not normalized: %v", fields)
	}
}

func TestParseFrontmatterNoFrontmatter(t *testing.T) {
	// No leading --- → candidate (it looks like a file but not a definition).
	if _, status := ParseFrontmatter([]byte("# Solo un título\nname: x\n")); status != ReadCandidate {
		t.Fatalf("status = %q, want candidate (no frontmatter)", status)
	}
}

func TestParseFrontmatterUnclosed(t *testing.T) {
	// --- opens but never closes → candidate.
	if _, status := ParseFrontmatter([]byte("---\nname: x\n")); status != ReadCandidate {
		t.Fatalf("status = %q, want candidate (unclosed)", status)
	}
}

func TestParseFrontmatterBinary(t *testing.T) {
	// A NUL byte → unreadable (a binary file named like a definition).
	data := append([]byte("---\nname: x\n---\n"), 0x00, 0x01, 0x02)
	if _, status := ParseFrontmatter(data); status != ReadUnreadable {
		t.Fatalf("status = %q, want unreadable (binary)", status)
	}
}

func TestParseFrontmatterNoFields(t *testing.T) {
	// A header with no key:value fields → candidate.
	if _, status := ParseFrontmatter([]byte("---\n---\n")); status != ReadCandidate {
		t.Fatalf("status = %q, want candidate (no fields)", status)
	}
}

func TestParseFrontmatterTooLarge(t *testing.T) {
	// A frontmatter that does not close within the cap → too_large.
	var b strings.Builder
	b.WriteString("---\nname: x\n")
	b.WriteString(strings.Repeat("padding: value\n", MaxFrontmatterBytes/13+10))
	if _, status := ParseFrontmatter([]byte(b.String())); status != ReadTooLarge {
		t.Fatalf("status = %q, want too_large", status)
	}
}

func TestParseFrontmatterNestedSkipped(t *testing.T) {
	// Only flat "key: value" pairs: nested keys (indentation) are SKIPPED, never
	// parsed (no YAML structure → no pathological tree).
	data := []byte("---\nname: reviewer\ntools:\n  write: true\n  edit: false\n---\n")
	fields, status := ParseFrontmatter(data)
	if status != ReadOK {
		t.Fatalf("status = %q, want ok", status)
	}
	if fields["name"] != "reviewer" {
		t.Fatalf("name = %q", fields["name"])
	}
	if _, ok := fields["tools"]; ok {
		t.Fatalf("nested 'tools' was parsed (must be skipped, flat only): %v", fields)
	}
}
