//go:build !windows

// Instalación por USUARIO en POSIX (§1.4: servicio del usuario, nunca del
// sistema): PATH vía rc del shell (jamás /etc ni sudo), stop del daemon por
// señal, y arranque automático por OS (systemd --user / LaunchAgent).
package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// ---------------------------------------------------------------- PATH de usuario (rc del shell)

// homeDirOrErr resuelve el home del usuario (HOME; fallback USERPROFILE).
func homeDirOrErr() (string, error) {
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		home = strings.TrimSpace(os.Getenv("USERPROFILE"))
	}
	if home == "" {
		return "", fmt.Errorf("install: HOME no definida: no se puede resolver el home del usuario")
	}
	return home, nil
}

// rcCandidates: los rc donde puede vivir el PATH anotado (uninstall los
// escanea TODOS; install escribe en el del shell de la sesión).
func rcCandidates() []string {
	home, err := homeDirOrErr()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, ".profile"),
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".zshrc"),
	}
}

// rcFileForShell: el rc del shell de la sesión (zsh → ~/.zshrc; resto →
// ~/.profile).
func rcFileForShell() (string, error) {
	home, err := homeDirOrErr()
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(strings.ToLower(os.Getenv("SHELL")), "zsh") {
		return filepath.Join(home, ".zshrc"), nil
	}
	return filepath.Join(home, ".profile"), nil
}

// readRcLines lee las líneas de un rc (inexistente → vacío).
func readRcLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("install: leyendo %s: %w", path, err)
	}
	return strings.Split(string(b), "\n"), nil
}

// writeRcLines reescribe un rc (permisos preservados por OpenFile con el
// modo original si existe, 0644 si es nuevo).
func writeRcLines(path string, lines []string) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	content := strings.Join(lines, "\n")
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return os.WriteFile(path, []byte(content), mode)
}

// userPathInstall añade ~/.<bin dir> al PATH del usuario vía rc del shell:
// si ya está en el PATH de la sesión o ya está anotado en un rc → no-op
// (idempotente).
func userPathInstall(dir string) (changed bool, detail string, err error) {
	if pathContainsDir(os.Getenv("PATH"), dir) {
		return false, fmt.Sprintf("%s ya está en el PATH de la sesión: sin cambios", dir), nil
	}
	for _, rc := range rcCandidates() {
		lines, rerr := readRcLines(rc)
		if rerr != nil {
			return false, "", rerr
		}
		if rcHasDir(lines, dir) {
			return false, fmt.Sprintf("%s ya está anotado en %s: sin cambios (idempotente)", dir, rc), nil
		}
	}
	rc, err := rcFileForShell()
	if err != nil {
		return false, "", err
	}
	lines, err := readRcLines(rc)
	if err != nil {
		return false, "", err
	}
	newLines, changed := rcWithLine(lines, dir)
	if !changed {
		return false, fmt.Sprintf("%s ya está anotado en %s: sin cambios", dir, rc), nil
	}
	if err := writeRcLines(rc, newLines); err != nil {
		return false, "", fmt.Errorf("install: escribiendo %s: %w", rc, err)
	}
	return true, fmt.Sprintf("añadido al PATH del usuario vía %s — el PATH nuevo vale al reabrir el terminal", rc), nil
}

// userPathHas: ¿la carpeta está en el PATH de la sesión o anotada en un rc?
func userPathHas(dir string) bool {
	if pathContainsDir(os.Getenv("PATH"), dir) {
		return true
	}
	for _, rc := range rcCandidates() {
		lines, err := readRcLines(rc)
		if err == nil && rcHasDir(lines, dir) {
			return true
		}
	}
	return false
}

// userPathRemove quita de los rc SOLO las líneas que referencian la carpeta
// (jamás limpiar el rc entero ni otras entradas del PATH).
func userPathRemove(dir string) (removed bool, detail string, err error) {
	var tocados []string
	for _, rc := range rcCandidates() {
		lines, rerr := readRcLines(rc)
		if rerr != nil {
			return false, "", rerr
		}
		newLines, changed := rcWithoutDir(lines, dir)
		if !changed {
			continue
		}
		if werr := writeRcLines(rc, newLines); werr != nil {
			return false, "", fmt.Errorf("uninstall: escribiendo %s: %w", rc, werr)
		}
		tocados = append(tocados, rc)
	}
	if len(tocados) == 0 {
		return false, fmt.Sprintf("%s no estaba anotado en ningún rc del shell: sin cambios (idempotente)", dir), nil
	}
	return true, fmt.Sprintf("quitado del PATH del usuario SOLO el entry %s de %s (el resto de los rc intacto)", dir, strings.Join(tocados, ", ")), nil
}

// ---------------------------------------------------------------- stop del daemon (señales)

// stopDaemonPID: shutdown elegante (SIGTERM; el daemon cierra limpio y libera
// el lock al recibir señal, §1.4).
func stopDaemonPID(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGTERM)
}

func forceKillDaemonPID(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGKILL)
}

// ---------------------------------------------------------------- run-now

// startWatchDetached lanza `<exe> watch` en su propia sesión (Setsid) y no
// espera: el daemon queda en background.
func startWatchDetached(exe string) error {
	cmd := exec.Command(exe, "watch")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

// ---------------------------------------------------------------- autostart (escritura común)

// writeAutostartPOSIX escribe el ARCHIVO de autostart del usuario (§1.4) y
// devuelve su ruta ("" si falló, con el paso ya registrado). La ACTIVACIÓN
// (systemctl --user / launchctl) es por-OS. Escritura testeable en las tres
// plataformas; la ejecución real del supervisor queda [A VERIFICAR por CI].
func writeAutostartPOSIX(b *checkBuilder, exe string) string {
	switch runtime.GOOS {
	case "linux":
		unit, err := unitPath()
		if err != nil {
			b.add("install", "unidad systemd --user", CheckFAIL, err.Error())
			return ""
		}
		home, err := homeDirOrErr()
		if err != nil {
			b.add("install", "unidad systemd --user", CheckFAIL, err.Error())
			return ""
		}
		dir := filepath.Dir(unit)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.add("install", "unidad systemd --user", CheckFAIL, fmt.Sprintf("creando %s: %v", dir, err))
			return ""
		}
		if err := os.WriteFile(unit, []byte(systemdUnitContent(exe, home)), 0o644); err != nil {
			b.add("install", "unidad systemd --user", CheckFAIL, fmt.Sprintf("escribiendo %s: %v", unit, err))
			return ""
		}
		b.add("install", "unidad systemd --user", CheckOK, fmt.Sprintf("unidad escrita: %s (ExecStart=%s watch, Restart=on-failure + RestartSec — Encargo 6: si el daemon muere, systemd lo relanza; sesión del usuario, sin elevación)", unit, exe))
		return unit
	case "darwin":
		plist, err := plistPath()
		if err != nil {
			b.add("install", "LaunchAgent", CheckFAIL, err.Error())
			return ""
		}
		dir := filepath.Dir(plist)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.add("install", "LaunchAgent", CheckFAIL, fmt.Sprintf("creando %s: %v", dir, err))
			return ""
		}
		if err := os.WriteFile(plist, []byte(launchdPlistContent(exe)), 0o644); err != nil {
			b.add("install", "LaunchAgent", CheckFAIL, fmt.Sprintf("escribiendo %s: %v", plist, err))
			return ""
		}
		b.add("install", "LaunchAgent", CheckOK, fmt.Sprintf("plist escrito: %s (RunAtLoad + KeepAlive con reinicio al fallar — Encargo 6: si el daemon muere, launchd lo relanza; sesión del usuario, sin elevación — jamás /Library/LaunchDaemons)", plist))
		return plist
	}
	return ""
}

// unitPath: ruta de la unidad systemd --user.
func unitPath() (string, error) {
	home, err := homeDirOrErr()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", "agentwatch.service"), nil
}

// plistPath: ruta del LaunchAgent.
func plistPath() (string, error) {
	home, err := homeDirOrErr()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", "com.agentwatch.plist"), nil
}

// processIsElevated: en POSIX la elevación se mira con euid (warnElevation).
func processIsElevated() (bool, error) { return false, nil }
