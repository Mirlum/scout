package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// PathSet agrupa las rutas del sistema local de agentwatch (§1.1, §8.1):
// datadir por OS, configdir (D8) y las rutas derivadas del diseño.
type PathSet struct {
	Datadir    string // <datadir> del usuario (§1.1): %LOCALAPPDATA%\agentwatch (Windows), ~/.local/share/agentwatch (Linux, respeta XDG_DATA_HOME), ~/Library/Application Support/agentwatch (macOS)
	ConfigDir  string // ~/.config/agentwatch (D8: config.toml; respeta XDG_CONFIG_HOME)
	Buffer     string // <datadir>/buffer.db (§5) — buffer SQLite WAL
	HashKey    string // <datadir>/hash.key (§6.2) — clave de hash local: 0600 / ACL solo-usuario; NUNCA viaja ni se commitea
	DaemonLock string // <datadir>/daemon.lock (§1.4, C2) — lock a nivel de SO del daemon (flock/LockFileEx), JAMÁS el SQLite
	ManifestsD string // <configdir>/manifests.d (§3.1, ADR-0007) — overrides de manifiestos
}

// Default resuelve el PathSet del entorno real del proceso. Sin efectos
// colaterales: no crea directorios (usa Ensure() de forma explícita).
func Default() (PathSet, error) {
	return fromEnv(os.Getenv)
}

// fromEnv resuelve con un getter inyectable para tests (env sintética, §9.3).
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

// datadir resuelve el directorio de datos por OS (§1.1):
//   - Windows: %LOCALAPPDATA%\agentwatch
//   - macOS:   ~/Library/Application Support/agentwatch
//   - Linux:   $XDG_DATA_HOME/agentwatch si está definida, si no ~/.local/share/agentwatch
//
// [A VERIFICAR] convenciones exactas por OS en CI de las 3 plataformas (§9.3).
func datadir(getenv func(string) string) (string, error) {
	switch runtime.GOOS {
	case "windows":
		base := getenv("LOCALAPPDATA")
		if base == "" {
			return "", ErrDatadirNoResuelto("LOCALAPPDATA")
		}
		return filepath.Join(base, "agentwatch"), nil
	case "darwin":
		home := getenv("HOME")
		if home == "" {
			return "", ErrDatadirNoResuelto("HOME")
		}
		return filepath.Join(home, "Library", "Application Support", "agentwatch"), nil
	default: // linux y resto de POSIX
		if x := getenv("XDG_DATA_HOME"); x != "" {
			return filepath.Join(x, "agentwatch"), nil
		}
		home := getenv("HOME")
		if home == "" {
			return "", ErrDatadirNoResuelto("HOME")
		}
		return filepath.Join(home, ".local", "share", "agentwatch"), nil
	}
}

// configDir resuelve el directorio de configuración (D8): ~/.config/agentwatch
// en todos los OS, respetando XDG_CONFIG_HOME. En Windows ~ es %USERPROFILE%.
// §3.1 ubica aquí los overrides: <configdir>/manifests.d/*.yaml.
func configDir(getenv func(string) string) (string, error) {
	if x := getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "agentwatch"), nil
	}
	home := getenv("HOME")
	if runtime.GOOS == "windows" && home == "" {
		home = getenv("USERPROFILE")
	}
	if home == "" {
		return "", ErrDatadirNoResuelto("HOME")
	}
	return filepath.Join(home, ".config", "agentwatch"), nil
}

// ErrDatadirNoResuelto es el error cuando la variable de entorno raíz del
// datadir no está definida en el OS correspondiente.
type ErrDatadirNoResuelto string

func (e ErrDatadirNoResuelto) Error() string {
	return fmt.Sprintf("paths: variable %s no definida: no se puede resolver el datadir de agentwatch (§1.1)", string(e))
}

// Ensure crea los directorios del PathSet de forma EXPLÍCITA (llamada por el
// daemon o por un comando que vaya a escribir; nunca como efecto colateral de
// importar o de resolver rutas). El datadir se crea con permisos de
// solo-usuario en POSIX (0700); hash.key restringe aún más su propio archivo
// (§6.2, en redact).
func (p PathSet) Ensure() error {
	for _, dir := range []string{p.Datadir, p.ConfigDir, p.ManifestsD} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("paths: creando %s: %w", dir, err)
		}
	}
	return nil
}

// ErrRutaNoResuelta: una ruta no resoluble NO es error fatal (§2.0) — el
// llamador decide (genera harness.not_installed / UNKNOWN); este es el
// centinela que las capas superiores reconocen.
var ErrRutaNoResuelta = errors.New("paths: ruta no resoluble")

// Expand resuelve las expansiones de las rutas declaradas (§2.0): ~ y ~/ (o
// ~\), %VAR% (estilo Windows), $VAR y ${VAR} (estilo POSIX). Devuelve
// ErrRutaNoResuelta si la ruta depende de una variable indefinida o no hay
// home — las capas superiores lo convierten en harness.not_installed (§2.0),
// no en error fatal.
func Expand(p string) (string, error) {
	return expandWith(os.Getenv, p)
}

// expandWith replica Expand con env inyectable (tests de contrato con env
// sintética, §9.3).
func expandWith(getenv func(string) string, p string) (string, error) {
	// 1) ~ → home (solo al inicio).
	if p == "~" || strings.HasPrefix(p, "~"+string(os.PathSeparator)) || strings.HasPrefix(p, "~\\") || strings.HasPrefix(p, "~/") {
		home := homeOf(getenv)
		if home == "" {
			return "", fmt.Errorf("%w: ~ sin HOME/USERPROFILE en %q", ErrRutaNoResuelta, p)
		}
		p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), string(os.PathSeparator)))
	}

	// 2) %VAR% — estilo Windows, en cualquier OS (los manifiestos declaran
	//    rutas por OS y los tests de contrato las resuelven en cualquiera, §9.3).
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
				// % sin cierre: literal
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
				return "", fmt.Errorf("%w: %% %s %% indefinida en %q", ErrRutaNoResuelta, name, p)
			}
			b.WriteString(v)
		}
		p = b.String()
	}

	// 3) $VAR / ${VAR} — estilo POSIX.
	if strings.Contains(p, "$") {
		resolved, incompleta := osExpand(p, getenv)
		if incompleta {
			// quedaron variables sin resolver (indefinidas)
			return "", fmt.Errorf("%w: variable $ indefinida en %q", ErrRutaNoResuelta, p)
		}
		p = resolved
	}
	return p, nil
}

// osExpand replica os.Expand con getter inyectable; reporta si quedó alguna
// variable indefinida.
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
