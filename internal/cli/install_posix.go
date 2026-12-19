//go:build !windows

// Per-USER install on POSIX (§1.4: the user's service, never the
// system's): PATH via the shell's rc (never /etc nor sudo), daemon stop by
// signal, and per-OS autostart (systemd --user / LaunchAgent).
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

// ---------------------------------------------------------------- user PATH (shell rc)

// homeDirOrErr resolves the user's home (HOME; fallback USERPROFILE).
func homeDirOrErr() (string, error) {
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		home = strings.TrimSpace(os.Getenv("USERPROFILE"))
	}
	if home == "" {
		return "", fmt.Errorf("install: HOME not set: cannot resolve the user's home")
	}
	return home, nil
}

// rcCandidates: the rcs where the written PATH may live (uninstall
// scans ALL of them; install writes into the session's shell rc).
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

// rcFileForShell: the session's shell rc (zsh → ~/.zshrc; otherwise →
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

// readRcLines reads an rc's lines (nonexistent → empty).
func readRcLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("install: reading %s: %w", path, err)
	}
	return strings.Split(string(b), "\n"), nil
}

// writeRcLines rewrites an rc (permissions preserved by OpenFile with the
// original mode if it exists, 0644 if new).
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

// userPathInstall adds ~/.<bin dir> to the user's PATH via the shell's rc:
// if it is already in the session's PATH or already written in an rc → no-op
// (idempotent).
func userPathInstall(dir string) (changed bool, detail string, err error) {
	if pathContainsDir(os.Getenv("PATH"), dir) {
		return false, fmt.Sprintf("%s already in the session's PATH: no changes", dir), nil
	}
	for _, rc := range rcCandidates() {
		lines, rerr := readRcLines(rc)
		if rerr != nil {
			return false, "", rerr
		}
		if rcHasDir(lines, dir) {
			return false, fmt.Sprintf("%s already written in %s: no changes (idempotent)", dir, rc), nil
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
		return false, fmt.Sprintf("%s already written in %s: no changes", dir, rc), nil
	}
	if err := writeRcLines(rc, newLines); err != nil {
		return false, "", fmt.Errorf("install: writing %s: %w", rc, err)
	}
	return true, fmt.Sprintf("added to the user's PATH via %s — the new PATH takes effect when the terminal is reopened", rc), nil
}

// userPathHas: is the folder in the session's PATH or written in an rc?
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

// userPathRemove removes from the rcs ONLY the lines that reference the
// folder (never cleans the whole rc nor other PATH entries).
func userPathRemove(dir string) (removed bool, detail string, err error) {
	var touched []string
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
			return false, "", fmt.Errorf("uninstall: writing %s: %w", rc, werr)
		}
		touched = append(touched, rc)
	}
	if len(touched) == 0 {
		return false, fmt.Sprintf("%s was not written in any shell rc: no changes (idempotent)", dir), nil
	}
	return true, fmt.Sprintf("removed from the user's PATH only the entry %s from %s (the rest of the rcs untouched)", dir, strings.Join(touched, ", ")), nil
}

// ---------------------------------------------------------------- daemon stop (signals)

// stopDaemonPID: graceful shutdown (SIGTERM; the daemon closes cleanly and
// releases the lock on signal, §1.4).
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

// startWatchDetached launches `<exe> watch` in its own session (Setsid) and
// does not wait: the daemon stays in the background.
func startWatchDetached(exe string) error {
	cmd := exec.Command(exe, "watch")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

// ---------------------------------------------------------------- autostart (common write)

// writeAutostartPOSIX writes the user's autostart FILE (§1.4) and returns
// its path ("" if it failed, with the step already recorded). The
// ACTIVATION (systemctl --user / launchctl) is per-OS. Testable write on
// the three platforms; the real execution of the supervisor remains
// [TO BE VERIFIED by CI].
func writeAutostartPOSIX(b *checkBuilder, exe string) string {
	switch runtime.GOOS {
	case "linux":
		unit, err := unitPath()
		if err != nil {
			b.add("install", "systemd --user unit", CheckFAIL, err.Error())
			return ""
		}
		home, err := homeDirOrErr()
		if err != nil {
			b.add("install", "systemd --user unit", CheckFAIL, err.Error())
			return ""
		}
		dir := filepath.Dir(unit)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.add("install", "systemd --user unit", CheckFAIL, fmt.Sprintf("creating %s: %v", dir, err))
			return ""
		}
		if err := os.WriteFile(unit, []byte(systemdUnitContent(exe, home)), 0o644); err != nil {
			b.add("install", "systemd --user unit", CheckFAIL, fmt.Sprintf("writing %s: %v", unit, err))
			return ""
		}
		b.add("install", "systemd --user unit", CheckOK, fmt.Sprintf("unit written: %s (ExecStart=%s watch, Restart=on-failure + RestartSec — Task 6: if the daemon dies, systemd relaunches it; the user's session, no elevation)", unit, exe))
		return unit
	case "darwin":
		plist, err := plistPath()
		if err != nil {
			b.add("install", "LaunchAgent", CheckFAIL, err.Error())
			return ""
		}
		dir := filepath.Dir(plist)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.add("install", "LaunchAgent", CheckFAIL, fmt.Sprintf("creating %s: %v", dir, err))
			return ""
		}
		if err := os.WriteFile(plist, []byte(launchdPlistContent(exe)), 0o644); err != nil {
			b.add("install", "LaunchAgent", CheckFAIL, fmt.Sprintf("writing %s: %v", plist, err))
			return ""
		}
		b.add("install", "LaunchAgent", CheckOK, fmt.Sprintf("plist written: %s (RunAtLoad + KeepAlive with restart-on-failure — Task 6: if the daemon dies, launchd relaunches it; the user's session, no elevation — never /Library/LaunchDaemons)", plist))
		return plist
	}
	return ""
}

// unitPath: the systemd --user unit's path.
func unitPath() (string, error) {
	home, err := homeDirOrErr()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", "scout.service"), nil
}

// plistPath: the LaunchAgent's path.
func plistPath() (string, error) {
	home, err := homeDirOrErr()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", "com.scout.plist"), nil
}

// processIsElevated: on POSIX elevation is checked with euid (warnElevation).
func processIsElevated() (bool, error) { return false, nil }
