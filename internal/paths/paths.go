package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// PathSet groups the paths of Scout's local system (§1.1, §8.1):
// the per-OS datadir, configdir (D8), and the design-derived paths.
type PathSet struct {
	Datadir    string // the user's <datadir> (§1.1): %LOCALAPPDATA%\scout (Windows), ~/.local/share/scout (Linux, respects XDG_DATA_HOME), ~/Library/Application Support/scout (macOS)
	ConfigDir  string // ~/.config/scout (D8: config.toml; respects XDG_CONFIG_HOME)
	Buffer     string // <datadir>/buffer.db (§5) — buffer SQLite WAL
	HashKey    string // <datadir>/hash.key (§6.2) — local hash key: 0600 / user-only ACL; NEVER travels or is committed
	DaemonLock string // <datadir>/daemon.lock (§1.4, C2) — daemon OS-level lock (flock/LockFileEx), NEVER the SQLite
	ManifestsD string // <configdir>/manifests.d (§3.1, ADR-0007) — manifest overrides
}

// Default resolves the PathSet for the process's actual environment. No side
// effects: it does not create directories (use Ensure() explicitly).
func Default() (PathSet, error) {
	return fromEnv(os.Getenv)
}

// fromEnv resolves using an injectable getter for tests (synthetic environment, §9.3).
func fromEnv(getenv func(string) string) (PathSet, error) {
	datadir, err := datadir(getenv)
	if err != nil {
		return PathSet{}, err
	}
	cfgdir, err := configDir(getenv)
	if err != nil {
		return PathSet{}, err
	}
	return PathSet{
		Datadir:    datadir,
		ConfigDir:  cfgdir,
		Buffer:     filepath.Join(datadir, "buffer.db"),
		HashKey:    filepath.Join(datadir, "hash.key"),
		DaemonLock: filepath.Join(datadir, "daemon.lock"),
		ManifestsD: filepath.Join(cfgdir, "manifests.d"),
	}, nil
}

// datadir resolves the data directory by OS (§1.1, §2.0):
//   - Windows: %LOCALAPPDATA%\scout
//   - macOS:   $XDG_DATA_HOME/scout if defined, otherwise ~/Library/Application Support/scout
//   - Linux:   $XDG_DATA_HOME/scout if defined, otherwise ~/.local/share/scout
//
// [TO VERIFY] exact per-OS conventions in CI on all 3 platforms (§9.3).
func datadir(getenv func(string) string) (string, error) {
	switch runtime.GOOS {
	case "windows":
		base := getenv("LOCALAPPDATA")
		if base == "" {
			return "", ErrDatadirNoResuelto("LOCALAPPDATA")
		}
		return filepath.Join(base, "scout"), nil
	case "darwin":
		// §2.0: XDG_DATA_HOME is respected on macOS too when defined; the
		// native ~/Library/Application Support is the fallback.
		if x := getenv("XDG_DATA_HOME"); x != "" {
			return filepath.Join(x, "scout"), nil
		}
		home := getenv("HOME")
		if home == "" {
			return "", ErrDatadirNoResuelto("HOME")
		}
		return filepath.Join(home, "Library", "Application Support", "scout"), nil
	default: // Linux and the rest of POSIX
		if x := getenv("XDG_DATA_HOME"); x != "" {
			return filepath.Join(x, "scout"), nil
		}
		home := getenv("HOME")
		if home == "" {
			return "", ErrDatadirNoResuelto("HOME")
		}
		return filepath.Join(home, ".local", "share", "scout"), nil
	}
}

// configDir resolves the configuration directory (D8): ~/.config/scout
// on all OSes, respecting XDG_CONFIG_HOME. On Windows ~ is %USERPROFILE%.
// §3.1 locates the overrides here: <configdir>/manifests.d/*.yaml.
func configDir(getenv func(string) string) (string, error) {
	if x := getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "scout"), nil
	}
	home := getenv("HOME")
	if runtime.GOOS == "windows" && home == "" {
		home = getenv("USERPROFILE")
	}
	if home == "" {
		return "", ErrDatadirNoResuelto("HOME")
	}
	return filepath.Join(home, ".config", "scout"), nil
}

// ErrDatadirNoResuelto is the error returned when the root environment
// variable for the datadir is not defined on the corresponding OS.
type ErrDatadirNoResuelto string

func (e ErrDatadirNoResuelto) Error() string {
	return fmt.Sprintf("paths: variable %s not defined: scout's datadir cannot be resolved (§1.1)", string(e))
}

// Ensure explicitly creates the PathSet directories (called by the daemon
// or by a command that will write; never as a side effect of importing or
// resolving paths). The datadir is created with user-only permissions on
// POSIX (0700); hash.key further restricts its own file (§6.2, in redact).
func (p PathSet) Ensure() error {
	for _, dir := range []string{p.Datadir, p.ConfigDir, p.ManifestsD} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("paths: creating %s: %w", dir, err)
		}
	}
	return nil
}

// ErrRutaNoResuelta: an unresolvable path is NOT a fatal error (§2.0) —
// the caller decides (it generates harness.not_installed / UNKNOWN); this
// is the sentinel recognized by higher layers.
var ErrRutaNoResuelta = errors.New("paths: unresolvable path")

// Expand resolves expansions in declared paths (§2.0): ~ and ~/ (or
// ~\), %VAR% (Windows style), $VAR, and ${VAR} (POSIX style). It returns
// ErrRutaNoResuelta if the path depends on an undefined variable or there
// is no home — higher layers convert it to harness.not_installed (§2.0),
// not to a fatal error.
func Expand(p string) (string, error) {
	return expandWith(os.Getenv, p)
}

// expandWith replicates Expand with an injectable environment (contract tests
// with a synthetic environment, §9.3).
func expandWith(getenv func(string) string, p string) (string, error) {
	// 1) ~ → home (only at the start).
	if p == "~" || strings.HasPrefix(p, "~"+string(os.PathSeparator)) || strings.HasPrefix(p, "~\\") || strings.HasPrefix(p, "~/") {
		home := homeOf(getenv)
		if home == "" {
			return "", fmt.Errorf("%w: ~ without HOME/USERPROFILE in %q", ErrRutaNoResuelta, p)
		}
		p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), string(os.PathSeparator)))
	}

	// 2) %VAR% — Windows style, on any OS (manifests declare
	//    paths per OS and contract tests resolve them on any of them, §9.3).
	if strings.Contains(p, "%") {
		var b strings.Builder
		rest := p
		for {
			i := strings.Index(rest, "%")
			if i < 0 {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:i])
			rest = rest[i+1:]
			j := strings.Index(rest, "%")
			if j < 0 {
				// % without a closing delimiter: literal
				b.WriteString("%")
				b.WriteString(rest)
				rest = ""
				break
			}
			name := rest[:j]
			rest = rest[j+1:]
			if name == "" {
				b.WriteString("%%")
				continue
			}
			v := getenv(name)
			if v == "" {
				return "", fmt.Errorf("%w: %% %s %% undefined in %q", ErrRutaNoResuelta, name, p)
			}
			b.WriteString(v)
		}
		p = b.String()
	}

	// 3) $VAR / ${VAR} — POSIX style.
	if strings.Contains(p, "$") {
		resolved, incompleta := osExpand(p, getenv)
		if incompleta {
			// unresolved variables remained (undefined)
			return "", fmt.Errorf("%w: $ variable undefined in %q", ErrRutaNoResuelta, p)
		}
		p = resolved
	}
	return p, nil
}

// osExpand replicates os.Expand with an injectable getter; it reports whether any
// undefined variable remains.
func osExpand(s string, getenv func(string) string) (string, bool) {
	var b strings.Builder
	incompleta := false
	i := 0
	for i < len(s) {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 >= len(s) {
			b.WriteByte('$')
			break
		}
		switch {
		case s[i+1] == '{':
			if end := strings.IndexByte(s[i+2:], '}'); end >= 0 {
				name := s[i+2 : i+2+end]
				if v := getenv(name); v != "" {
					b.WriteString(v)
				} else {
					incompleta = true
				}
				i = i + 2 + end + 1
				continue
			}
			b.WriteString(s[i:])
			i = len(s)
		case isEnvNameStart(s[i+1]):
			j := i + 1
			for j < len(s) && isEnvNameRune(s[j]) {
				j++
			}
			if v := getenv(s[i+1 : j]); v != "" {
				b.WriteString(v)
			} else {
				incompleta = true
			}
			i = j
		default:
			b.WriteByte('$')
			b.WriteByte(s[i+1])
			i += 2
		}
	}
	return b.String(), incompleta
}

func isEnvNameStart(c byte) bool {
	return c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}
func isEnvNameRune(c byte) bool { return isEnvNameStart(c) || (c >= '0' && c <= '9') }

func homeOf(getenv func(string) string) string {
	home := getenv("HOME")
	if home == "" {
		home = getenv("USERPROFILE")
	}
	return home
}
