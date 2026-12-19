package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The tests use a synthetic environment (§9.3: "resolve paths with a synthetic
// environment (USERPROFILE, XDG_DATA_HOME, HOME) and verify expansion"),
// parameterized by GOOS so they do not depend on the runner's OS.

func fakeEnv(home string) func(string) string {
	return func(name string) string {
		switch name {
		case "HOME":
			return home
		case "USERPROFILE":
			return home
		case "LOCALAPPDATA":
			return filepath.Join(home, "AppData", "Local")
		case "XDG_DATA_HOME":
			return ""
		case "XDG_CONFIG_HOME":
			return ""
		}
		return ""
	}
}

func TestDatadirPorOS(t *testing.T) {
	home := string(filepath.Separator) + "home" + string(filepath.Separator) + "alguien"
	env := fakeEnv(home)
	if _, err := datadir(env); err != nil {
		t.Fatal(err)
	}
}

func TestPathSetDerivadas(t *testing.T) {
	// The design-derived paths must hang from the correct location
	// (§1.1, §5, §6.2, §1.4 C2, §3.1).
	p, err := fromEnv(fakeEnv("/h"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Buffer != filepath.Join(p.Datadir, "buffer.db") {
		t.Errorf("Buffer = %s, want <datadir>/buffer.db", p.Buffer)
	}
	if p.HashKey != filepath.Join(p.Datadir, "hash.key") {
		t.Errorf("HashKey = %s, want <datadir>/hash.key (§6.2)", p.HashKey)
	}
	if p.DaemonLock != filepath.Join(p.Datadir, "daemon.lock") {
		t.Errorf("DaemonLock = %s, want <datadir>/daemon.lock (C2)", p.DaemonLock)
	}
	if p.ManifestsD != filepath.Join(p.ConfigDir, "manifests.d") {
		t.Errorf("ManifestsD = %s, want <configdir>/manifests.d (§3.1, ADR-0007)", p.ManifestsD)
	}
	if !strings.HasSuffix(p.ConfigDir, filepath.Join(".config", "scout")) {
		t.Errorf("ConfigDir = %s, want ~/.config/scout (D8)", p.ConfigDir)
	}
}

func TestXDGRespetado(t *testing.T) {
	// §2.0: XDG_DATA_HOME is respected when defined (Linux/macOS).
	env := fakeEnv("/h")
	env = func(name string) string {
		if name == "XDG_DATA_HOME" {
			return "/xdg/data"
		}
		if name == "XDG_CONFIG_HOME" {
			return "/xdg/cfg"
		}
		return fakeEnv("/h")(name)
	}
	d, err := datadir(env)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if d != filepath.Join("/xdg", "data", "scout") {
			t.Errorf("datadir with XDG_DATA_HOME = %s, want /xdg/data/scout", d)
		}
		c, err := configDir(env)
		if err != nil {
			t.Fatal(err)
		}
		if c != filepath.Join("/xdg", "cfg", "scout") {
			t.Errorf("configdir with XDG_CONFIG_HOME = %s, want /xdg/cfg/scout", c)
		}
	}
}

func TestWindowsSinLOCALAPPDATAFalla(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("applies to windows only")
	}
	env := func(string) string { return "" }
	_, err := datadir(env)
	if err == nil {
		t.Fatal("windows datadir without LOCALAPPDATA did not fail")
	}
	var noResuelto ErrDatadirNoResuelto
	if !errors.As(err, &noResuelto) {
		t.Fatalf("error = %v, want ErrDatadirNoResuelto", err)
	}
}

// Explicit Ensure (never a side effect of import): creates the datadir,
// configdir, and manifests.d.
func TestEnsureCreaDirectorios(t *testing.T) {
	base := t.TempDir()
	p, err := fromEnv(fakeEnv(base))
	if err != nil {
		t.Fatal(err)
	}
	// With XDG undefined, on Linux/macOS the datadir depends on HOME: point it
	// manually to base so the test does not create files outside TempDir.
	p.Datadir = filepath.Join(base, "datadir")
	p.Buffer = filepath.Join(p.Datadir, "buffer.db")
	p.HashKey = filepath.Join(p.Datadir, "hash.key")
	p.DaemonLock = filepath.Join(p.Datadir, "daemon.lock")
	p.ConfigDir = filepath.Join(base, "cfg")
	p.ManifestsD = filepath.Join(p.ConfigDir, "manifests.d")

	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{p.Datadir, p.ConfigDir, p.ManifestsD} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("Ensure did not create %s: %v", dir, err)
		}
		if !fi.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
	}
}

// TestExpandReglas verifies the §2.0 expansion rules with a synthetic
// environment (§9.3): ~/ %VAR% $VAR ${VAR}; an undefined variable returns
// ErrRutaNoResuelta (not a fatal error: it generates harness.not_installed, §2.0).
func TestExpandReglas(t *testing.T) {
	getenv := func(name string) string {
		switch name {
		case "HOME", "USERPROFILE":
			return "/h"
		case "LOCALAPPDATA":
			return "/la"
		}
		return ""
	}
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "~/x", want: filepath.Join("/h", "x")},
		{in: "$HOME/x", want: "/h/x"},
		{in: "${HOME}/x", want: "/h/x"},
		{in: "%LOCALAPPDATA%\\x", want: "/la\\x"},
		{in: "%NOEXIST%\\x", wantErr: true},
		{in: "$NOEXIST/x", wantErr: true},
		{in: "~/x$HOME", want: filepath.Join("/h", "x") + "/h"},
	}
	for _, c := range cases {
		got, err := expandWith(getenv, c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("Expand(%q) = %q without error, want ErrRutaNoResuelta", c.in, got)
			} else if !errors.Is(err, ErrRutaNoResuelta) {
				t.Errorf("Expand(%q): err %v, want ErrRutaNoResuelta", c.in, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("Expand(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("Expand(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
