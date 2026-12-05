// Ciclo de vida del binario: `agentwatch install` / `agentwatch uninstall`
// (post-hito 1, Opción A: el binario ES el instalador). Instalación POR
// USUARIO (§1.4, regla de diseño — NUNCA un servicio del sistema con
// elevación):
//
//   - binario en ejecución → carpeta del usuario (%LOCALAPPDATA%\agentwatch-bin
//     en Windows, ~/.local/bin en Linux/macOS), idempotente (reemplaza si el
//     origen es más nuevo; error claro si el binario está en uso).
//   - carpeta añadida al PATH DEL USUARIO (HKCU\Environment en Windows; rc del
//     shell en POSIX) — jamás el PATH del sistema ni elevación.
//   - arranque automático DEL USUARIO: tarea programada ONLOGON /RL LIMITED
//     (Windows, schtasks por argv-lista — jamás interpolación de shell, §2.1.2),
//     unidad `systemd --user` (Linux), LaunchAgent (macOS).
//
// `uninstall` revierte exactamente esos pasos en orden (daemon → autostart →
// PATH → binario → datos), es idempotente (sin instalación previa → mensaje
// claro, exit 0) y por defecto CONSERVA datadir+config (y hash.key, R8).
//
// Este archivo concentra los HELPERS COMPARTIDOS del par; los comandos viven
// en install.go y uninstall.go, y lo específico por OS en
// install_windows.go / install_posix.go / install_linux.go / install_darwin.go
// (misma firma por plataforma) y install_templates.go (plantillas puras).
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"agentwatch/internal/daemon"
	"agentwatch/internal/paths"
	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// selfExePath es el binario EN EJECUCIÓN (os.Executable + symlinks
// resueltos). Var inyectable para tests (el binario real se compila aparte).
var selfExePath = func() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// ---------------------------------------------------------------- destinos

// installDest resuelve la carpeta de instalación DEL USUARIO y el binario
// destino por OS (§1.4: nunca rutas de sistema que pidan elevación).
func installDest() (dir, exe string, err error) {
	switch runtime.GOOS {
	case "windows":
		base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		if base == "" {
			return "", "", errors.New("install: LOCALAPPDATA no definida: no se puede resolver la carpeta de instalación del usuario (§1.1)")
		}
		dir = filepath.Join(base, "agentwatch-bin")
		exe = filepath.Join(dir, "agentwatch.exe")
	default:
		home := strings.TrimSpace(os.Getenv("HOME"))
		if home == "" {
			home = strings.TrimSpace(os.Getenv("USERPROFILE"))
		}
		if home == "" {
			return "", "", errors.New("install: HOME no definida: no se puede resolver la carpeta de instalación del usuario (§1.1)")
		}
		dir = filepath.Join(home, ".local", "bin")
		exe = filepath.Join(dir, "agentwatch")
	}
	return dir, exe, nil
}

// autostartInstall lo implementa cada plataforma en su archivo (misma firma
// en las tres): tarea programada (Windows), unidad systemd --user (Linux) o
// LaunchAgent (macOS) — siempre del USUARIO, sin elevación (§1.4).

// dirExists informa si existe y ES un directorio (datadir/configdir).
func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// ---------------------------------------------------------------- binario

// copyBinaryTo copia el binario en ejecución a dst de forma idempotente:
// si ya corre desde dst → nada; si dst no es más viejo que el origen → nada;
// si no, reemplaza. Error claro si el binario destino está EN USO.
func copyBinaryTo(src, dst string) (string, error) {
	if same, err := sameResolvedPath(src, dst); err == nil && same {
		return fmt.Sprintf("el binario en ejecución YA ES %s (instalado aquí): nada que copiar (idempotente)", dst), nil
	}
	si, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("install: stat del binario en ejecución %s: %w", src, err)
	}
	if di, err := os.Stat(dst); err == nil && di.Size() == si.Size() && !si.ModTime().After(di.ModTime()) {
		return fmt.Sprintf("ya instalado en %s y no más viejo que el origen: sin cambios", dst), nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", fmt.Errorf("install: creando %s: %w", filepath.Dir(dst), err)
	}
	tmp := dst + ".install"
	if err := copyFileMode(src, tmp, 0o755); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("install: copiando a %s: %w", tmp, err)
	}
	// Reemplazo: rename directo (POSIX sustituye el existente); si falla
	// (Windows con dst en ejecución) se intenta remove+rename y el error se
	// enriquece con el diagnóstico del lock del daemon.
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(dst)
		if err2 := os.Rename(tmp, dst); err2 != nil {
			_ = os.Remove(tmp)
			return "", wrapInUse(err2, dst)
		}
	}
	return fmt.Sprintf("copiado %s → %s (reemplazo)", src, dst), nil
}

// wrapInUse convierte un fallo de reemplazo en el error claro del §1.4: el
// binario puede estar EN USO (¿daemon `watch` corriendo desde ahí?).
func wrapInUse(err error, dst string) error {
	hint := ""
	if ps, derr := paths.Default(); derr == nil {
		if probe, perr := daemon.ProbeLock(ps.DaemonLock); perr == nil && probe.Running() && probe.HolderPID > 0 {
			if exe, _ := processExe(probe.HolderPID); exe != "" && samePathFold(exe, dst) {
				hint = fmt.Sprintf(" — el PID %d (daemon `agentwatch watch`) corre desde ese binario: deténlo primero (p. ej. `agentwatch uninstall`)", probe.HolderPID)
			}
		}
	}
	return fmt.Errorf("install: reemplazando %s: %v%s (¿binario EN USO? detén el proceso que corre desde ahí y reintenta; §1.4: agentwatch se instala solo por usuario, sin elevación)", dst, err, hint)
}

// processExe lee el exe de un PID (best-effort, gopsutil v4 — ya en el árbol
// por la corroboración de procesos A2).
func processExe(pid int) (string, error) {
	proc, err := gopsprocess.NewProcess(int32(pid))
	if err != nil {
		return "", err
	}
	return proc.Exe()
}

// copyFileMode copia src→dst con el modo indicado.
func copyFileMode(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err = out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// isTTYReader informa si el reader es la terminal real (prompt solo en TTY;
// en scripts/pipes sin --yes → error claro).
func isTTYReader(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && isTTY(f)
}

// ---------------------------------------------------------------- helpers de rutas

// samePathFold compara rutas (case-insensitive en Windows, sensible en POSIX).
func samePathFold(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// sameResolvedPath compara dos rutas con symlinks resueltos (best-effort).
func sameResolvedPath(a, b string) (bool, error) {
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false, err
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false, err
	}
	return samePathFold(ra, rb), nil
}

// warnElevation avisa honestamente si el proceso corre elevado (§1.4: la
// instalación es del USUARIO — un install elevado escribiría tarea/PATH del
// contexto equivocado).
func warnElevation(b *checkBuilder) {
	switch runtime.GOOS {
	case "windows":
		if elev, err := processIsElevated(); err == nil && elev {
			b.add("install", "elevación", CheckWARN, "proceso ELEVADO: agentwatch se instala SOLO por usuario (§1.4, jamás elevación) — ciérralo y corre `agentwatch install` sin administrador para no dejar tarea/PATH en el contexto equivocado")
		}
	default:
		if os.Geteuid() == 0 {
			b.add("install", "elevación", CheckWARN, "corriendo como root: agentwatch se instala SOLO por usuario (§1.4) — revisa que no se hayan escrito rutas de root")
		}
	}
}

// ---------------------------------------------------------------- argv puros

// Args de schtasks como argv-listas (§2.1.2 aplicado al propio binario:
// JAMÁS shell=True ni interpolación de strings del usuario). /TR lleva el
// comando ENTRE COMILLAS internas + ` watch` (ruta con espacios segura);
// /RL LIMITED = sin elevación, y NUNCA /RU SYSTEM (§1.4). /F hace la creación
// idempotente (recrea/actualiza la tarea si ya existía).
func schtasksCreateArgs(taskName, exe string) []string {
	return []string{"schtasks", "/Create", "/F", "/TN", taskName, "/TR", `"` + exe + `" watch`, "/SC", "ONLOGON", "/RL", "LIMITED"}
}

func schtasksDeleteArgs(taskName string) []string {
	return []string{"schtasks", "/Delete", "/TN", taskName, "/F"}
}

func schtasksQueryArgs(taskName string) []string {
	return []string{"schtasks", "/Query", "/TN", taskName}
}

// ---------------------------------------------------------------- helpers de PATH (puros)

// Semántica del PATH de usuario de Windows sobre el string crudo del registro
// (los entries pueden llevar %VAR%): funciones PURAS testeables.

func userPathEntries(raw string) []string { return strings.Split(raw, ";") }

// matchesPathEntry compara UN entry del PATH con una carpeta (expande %VAR%
// cuando puede; fallback literal; case-insensitive en Windows).
func matchesPathEntry(entry, dir string) bool {
	if strings.TrimSpace(entry) == "" {
		return false
	}
	if exp, err := paths.Expand(entry); err == nil {
		return samePathFold(exp, dir)
	}
	return samePathFold(entry, dir)
}

func userPathHasEntry(raw, dir string) bool {
	for _, e := range userPathEntries(raw) {
		if matchesPathEntry(e, dir) {
			return true
		}
	}
	return false
}

func userPathAppendEntry(raw, entry string) string {
	if strings.TrimSpace(raw) == "" {
		return entry
	}
	return strings.TrimRight(raw, ";") + ";" + entry
}

// userPathWithoutEntry quita SOLO el entry que matchea dir (jamás limpiar el
// PATH entero); false si no había nada que quitar.
func userPathWithoutEntry(raw, dir string) (string, bool) {
	entries := userPathEntries(raw)
	kept := make([]string, 0, len(entries))
	removed := false
	for _, e := range entries {
		if matchesPathEntry(e, dir) {
			removed = true
			continue
		}
		kept = append(kept, e)
	}
	if !removed {
		return raw, false
	}
	return strings.Join(kept, ";"), true
}
