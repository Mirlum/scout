// Tests for path normalization for keys (Assignment 7, I5): two
// variants of the SAME path produce the SAME hashable key; different
// paths never collapse.
package winpath

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNormalizeVariantesMismaRuta(t *testing.T) {
	if runtime.GOOS != "windows" {
		// On POSIX case IS significant: only the separator is canonicalized.
		if got, want := Normalize(`C:\Users\Casa\Documents\Terapp`), `C:/Users/Casa/Documents/Terapp`; got != want {
			t.Fatalf("Normalize posix = %q, want %q (ToSlash only)", got, want)
		}
		return
	}
	casos := [][2]string{
		{`C:\Users\Casa\Documents\Terapp`, "c:/users/casa/documents/terapp"},
		{"C:/Users/Casa/Documents/Terapp", "c:/users/casa/documents/terapp"},
		{"c:/USERS/CASA/DOCUMENTS/TERAPP", "c:/users/casa/documents/terapp"},
		{"  C:/Users/Casa/Documents/Terapp  ", "c:/users/casa/documents/terapp"},
	}
	for _, c := range casos {
		if got := Normalize(c[0]); got != c[1] {
			t.Errorf("Normalize(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	// All variants converge on THE SAME input key.
	salidas := map[string]bool{}
	for _, c := range casos {
		salidas[Normalize(c[0])] = true
	}
	if len(salidas) != 1 {
		t.Fatalf("variants of the same path → %d distinct keys: %v", len(salidas), salidas)
	}
}

func TestNormalizeFormasCortas83(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("§8.3 is Windows-only")
	}
	// Actual short component: the runner's TEMP usually has one; if not,
	// the nonexistent path with ~ does not expand and the input remains stable.
	corto := filepath.Join(`C:\PROGRA~1`, "x")
	largo := Normalize(corto)
	if strings.Contains(largo, "~") {
		// No expansion (does not exist or 8.3 is disabled): the result is still
		// canonical (ToSlash + case-fold) — the key is STABLE.
		if largo != "c:/progra~1/x" {
			t.Fatalf("Normalize without expansion = %q, want c:/progra~1/x", largo)
		}
		return
	}
	if strings.Contains(strings.ToLower(largo), "progra~1") {
		t.Fatalf("the short form survived: %q", largo)
	}
}

func TestNormalizeDistintasRutasNoColapsan(t *testing.T) {
	a := Normalize(`C:\Users\Casa\Documents\Terapp`)
	b := Normalize(`C:\Users\Casa\Documents\Managent`)
	if a == b {
		t.Fatalf("distinct paths collapsed to the same key: %q", a)
	}
	if got := Normalize(""); got != "" {
		t.Fatalf("Normalize(\"\") = %q, want \"\"", got)
	}
}
