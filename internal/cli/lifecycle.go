// Binary lifecycle: `scout install` / `scout uninstall`
// (post-milestone 1, Option A: the binary IS the installer). Install PER
// USER (§1.4, design rule — NEVER a system service with elevation):
//
//   - running binary → the user's folder (%LOCALAPPDATA%\scout-bin
//     on Windows, ~/.local/bin on Linux/macOS), idempotent (replaces if the
//     source is newer; clear error if the binary is in use).
//   - folder added to the USER's PATH (HKCU\Environment on Windows; shell rc
//     on POSIX) — never the system PATH nor elevation.
//   - USER autostart: ONLOGON /RL LIMITED scheduled task
//     (Windows, schtasks as an argv-list — never shell interpolation, §2.1.2),
//     `systemd --user` unit (Linux), LaunchAgent (macOS).
//
// `uninstall` reverts exactly those steps in order (daemon → autostart →
// PATH → binary → data), is idempotent (no previous install → clear
// message, exit 0) and by default KEEPS datadir+config (and hash.key, R8).
//
// This file holds the SHARED HELPERS of the pair; the commands live in
// install.go and uninstall.go, and the OS-specific code in
// install_windows.go / install_posix.go / install_linux.go / install_darwin.go
// (same signature per platform) and install_templates.go (pure templates).
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/paths"
	gopsprocess "github.com/shirou/gopsutil/v4/process"
)

// selfExePath is the RUNNING binary (os.Executable + symlinks
// resolved). Injectable var for tests (the real binary is compiled
// separately).
var selfExePath = func() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// ---------------------------------------------------------------- destinations

// installDest resolves the USER's install folder and the destination binary
// per OS (§1.4: never system paths that request elevation).
func installDest() (dir, exe string, err error) {
	switch runtime.GOOS {
	case "windows":
		base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		if base == "" {
			return "", "", errors.New("install: LOCALAPPDATA not set: cannot resolve the user's install folder (§1.1)")
		}
		dir = filepath.Join(base, "scout-bin")
		exe = filepath.Join(dir, "scout.exe")
	default:
		home := strings.TrimSpace(os.Getenv("HOME"))
		if home == "" {
			home = strings.TrimSpace(os.Getenv("USERPROFILE"))
		}
		if home == "" {
			return "", "", errors.New("install: HOME not set: cannot resolve the user's install folder (§1.1)")
		}
		dir = filepath.Join(home, ".local", "bin")
		exe = filepath.Join(dir, "scout")
	}
	return dir, exe, nil
}

// autostartInstall is implemented per platform in its file (same signature
// in the three): scheduled task (Windows), systemd --user unit (Linux) or
// LaunchAgent (macOS) — always the USER's, without elevation (§1.4).

// dirExists reports whether it exists and IS a directory (datadir/configdir).
func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// ---------------------------------------------------------------- binary

// copyBinaryTo copies the running binary to dst idempotently:
// already running from dst → nothing; dst is not older than the source → nothing;
// otherwise replace. Clear error if the destination binary is IN USE.
func copyBinaryTo(src, dst string) (string, error) {
	if same, err := sameResolvedPath(src, dst); err == nil && same {
		return fmt.Sprintf("the running binary IS ALREADY %s (installed here): nothing to copy (idempotent)", dst), nil
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("install: stat of the running binary %s: %w", src, err)
	}
	if dstInfo, err := os.Stat(dst); err == nil && dstInfo.Size() == srcInfo.Size() && !srcInfo.ModTime().After(dstInfo.ModTime()) {
		return fmt.Sprintf("already installed at %s and not older than the source: no changes", dst), nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", fmt.Errorf("install: creating %s: %w", filepath.Dir(dst), err)
	}
	tmp := dst + ".install"
	if err := copyFileMode(src, tmp, 0o755); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("install: copying to %s: %w", tmp, err)
	}
	// Replacement: direct rename (POSIX replaces the existing one); if it fails
	// (Windows with dst running) remove+rename is attempted and the error is
	// enriched with the daemon lock's diagnosis.
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(dst)
		if err2 := os.Rename(tmp, dst); err2 != nil {
			_ = os.Remove(tmp)
			return "", wrapInUse(err2, dst)
		}
	}
	return fmt.Sprintf("copied %s → %s (replacement)", src, dst), nil
}

// wrapInUse turns a replacement failure into §1.4's clear error: the
// binary may be IN USE (is the `watch` daemon running from there?).
func wrapInUse(err error, dst string) error {
	hint := ""
	if ps, derr := paths.Default(); derr == nil {
		if probe, perr := daemon.ProbeLock(ps.DaemonLock); perr == nil && probe.Running() && probe.HolderPID > 0 {
			if exe, _ := processExe(probe.HolderPID); exe != "" && samePathFold(exe, dst) {
				hint = fmt.Sprintf(" — PID %d (daemon `scout watch`) runs from that binary: stop it first (e.g. `scout uninstall`)", probe.HolderPID)
			}
		}
	}
	return fmt.Errorf("install: replacing %s: %v%s (binary IN USE? stop the process running from there and retry; §1.4: scout is installed per user only, without elevation)", dst, err, hint)
}

// processExe reads a PID's exe (best-effort, gopsutil v4 — already in the
// tree via the A2 process corroboration).
func processExe(pid int) (string, error) {
	proc, err := gopsprocess.NewProcess(int32(pid))
	if err != nil {
		return "", err
	}
	return proc.Exe()
}

// copyFileMode copies src→dst with the given mode.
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

// isTTYReader reports whether the reader is the real terminal (prompt only on
// TTY; in scripts/pipes without --yes → clear error).
func isTTYReader(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && isTTY(f)
}

// ---------------------------------------------------------------- path helpers

// samePathFold compares paths (case-insensitive on Windows, sensitive on POSIX).
func samePathFold(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// sameResolvedPath compares two paths with symlinks resolved (best-effort).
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

// warnElevation honestly warns if the process runs elevated (§1.4: the
// install is PER USER — an elevated install would write task/PATH in the
// wrong context).
func warnElevation(b *checkBuilder) {
	switch runtime.GOOS {
	case "windows":
		if elev, err := processIsElevated(); err == nil && elev {
			b.add("install", "elevation", CheckWARN, "ELEVATED process: scout is installed PER USER ONLY (§1.4, never elevation) — close it and run `scout install` without administrator so no task/PATH is left in the wrong context")
		}
	default:
		if os.Geteuid() == 0 {
			b.add("install", "elevation", CheckWARN, "running as root: scout is installed PER USER ONLY (§1.4) — check that no root paths were written")
		}
	}
}

// ---------------------------------------------------------------- pure argv

// schtasks args as argv-lists (§2.1.2 applied to the binary itself:
// NEVER shell=True nor interpolation of user strings). /TR carries the
// command IN internal quotes + ` watch` (space-safe path);
// /RL LIMITED = no elevation, and NEVER /RU SYSTEM (§1.4). /F makes creation
// idempotent (recreates/updates the task if it already existed).
func schtasksCreateArgs(taskName, exe string) []string {
	return []string{"schtasks", "/Create", "/F", "/TN", taskName, "/TR", `"` + exe + `" watch`, "/SC", "ONLOGON", "/RL", "LIMITED"}
}

func schtasksDeleteArgs(taskName string) []string {
	return []string{"schtasks", "/Delete", "/TN", taskName, "/F"}
}

func schtasksQueryArgs(taskName string) []string {
	return []string{"schtasks", "/Query", "/TN", taskName}
}

// ---------------------------------------------------------------- PATH helpers (pure)

// Windows user-PATH semantics over the registry's raw string
// (entries may carry %VAR%): PURE testable functions.

func userPathEntries(raw string) []string { return strings.Split(raw, ";") }

// matchesPathEntry compares ONE PATH entry with a folder (expands %VAR%
// when possible; literal fallback; case-insensitive on Windows).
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

// userPathWithoutEntry removes ONLY the entry matching dir (never cleans the
// whole PATH); false if there was nothing to remove.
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
