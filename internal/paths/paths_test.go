package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Los tests usan env sintética (§9.3: "resuelve rutas con env sintético
// (USERPROFILE, XDG_DATA_HOME, HOME) y verifica la expansión"), parametrizada
// por GOOS para no depender del OS del runner.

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
	// Las rutas derivadas del diseño deben colgar del lugar correcto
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
	if !strings.HasSuffix(p.ConfigDir, filepath.Join(".config", "agentwatch")) {
		t.Errorf("ConfigDir = %s, want ~/.config/agentwatch (D8)", p.ConfigDir)
	}
}

func TestXDGRespetado(t *testing.T) {
	// §2.0: XDG_DATA_HOME respetado cuando está definido (Linux/macOS).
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
		if d != filepath.Join("/xdg", "data", "agentwatch") {
			t.Errorf("datadir con XDG_DATA_HOME = %s, want /xdg/data/agentwatch", d)
		}
		c, err := configDir(env)
		if err != nil {
			t.Fatal(err)
		}
		if c != filepath.Join("/xdg", "cfg", "agentwatch") {
			t.Errorf("configdir con XDG_CONFIG_HOME = %s, want /xdg/cfg/agentwatch", c)
		}
	}
}

func TestWindowsSinLOCALAPPDATAFalla(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("solo aplica a windows")
	}
	env := func(string) string { return "" }
	_, err := datadir(env)
	if err == nil {
		t.Fatal("datadir windows sin LOCALAPPDATA no falló")
	}
	var noResuelto ErrDatadirNoResuelto
	if !errors.As(err, &noResuelto) {
		t.Fatalf("error = %v, want ErrDatadirNoResuelto", err)
	}
}

// Ensure explícito (nunca efecto colateral de importar): crea datadir,
// configdir y manifests.d.
func TestEnsureCreaDirectorios(t *testing.T) {
	base := t.TempDir()
	p, err := fromEnv(fakeEnv(base))
	if err != nil {
		t.Fatal(err)
	}
	// Con XDG indefinido, en Linux/macOS el datadir depende de HOME: apúntalo
	// manualmente al base para que el test no ensucie fuera de TempDir.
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
			t.Fatalf("Ensure no creó %s: %v", dir, err)
		}
		if !fi.IsDir() {
			t.Fatalf("%s no es directorio", dir)
		}
	}
}

// TestExpandReglas verifica las reglas de expansión de §2.0 con env sintética
// (§9.3): ~/ %VAR% $VAR ${VAR}; una variable indefinida devuelve
// ErrRutaNoResuelta (no error fatal: genera harness.not_installed, §2.0).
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
				t.Errorf("Expand(%q) = %q sin error, want ErrRutaNoResuelta", c.in, got)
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
