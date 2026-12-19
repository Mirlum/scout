//go:build !windows

// Supervision on POSIX (Task 6, req 4): `service status` queries the
// mechanism `install` already writes — Linux: the systemd --user unit with
// Restart=on-failure (+ RestartSec); macOS: the LaunchAgent with KeepAlive
// (SuccessfulExit=false: relaunches only if the daemon exited ≠ 0). Other OS:
// probing not supported, honest. The real EXECUTION of systemctl/launchctl
// remains [TO BE VERIFIED by CI]; the files ARE read here.
package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func supervisionProbe(taskName string) SupervisionInfo {
	switch runtime.GOOS {
	case "linux":
		return probeSystemdUnit()
	case "darwin":
		return probeLaunchAgent()
	default:
		return SupervisionInfo{Err: "supervision not supported on this OS (" + runtime.GOOS + ")"}
	}
}

// probeSystemdUnit reads the unit installLinux writes (unitPath, without
// systemctl): Installed = the file exists; Restart = it declares
// Restart=on-failure. The enabled state is queried with systemctl IF it is
// available (best effort: a failure does not change the verdict).
func probeSystemdUnit() SupervisionInfo {
	unit, err := unitPath()
	if err != nil {
		return SupervisionInfo{Err: err.Error()}
	}
	b, rerr := os.ReadFile(unit)
	if rerr != nil {
		return SupervisionInfo{Probed: true, Detail: "no systemd --user unit in " + unit + ": no autostart nor restart (run `scout install`)"}
	}
	content := string(b)
	if !unitHasRestartOnFailure(content) {
		return SupervisionInfo{Probed: true, Installed: true, Detail: "unit " + unit + " WITHOUT Restart=on-failure: reinstall with `scout install` so the daemon relaunches itself"}
	}
	detail := "unit " + unit + " with Restart=on-failure"
	if sec := unitRestartSec(content); sec != "" {
		detail += " (RestartSec=" + sec + ": if the daemon dies, systemd relaunches it)"
	} else {
		detail += " (if the daemon dies, systemd relaunches it)"
	}
	if out, eerr := execSystemctlIsEnabled(); eerr == nil {
		state := strings.TrimSpace(out)
		if state != "" && state != "enabled" {
			detail += " — state: " + state
		}
	}
	return SupervisionInfo{Probed: true, Installed: true, Restart: true, Detail: detail}
}

// unitHasRestartOnFailure: does the [Service] declare Restart=on-failure? (line
// match, whitespace tolerant).
func unitHasRestartOnFailure(content string) bool {
	for _, l := range strings.Split(content, "\n") {
		f := strings.TrimSpace(l)
		if strings.HasPrefix(f, "Restart") && strings.Contains(f, "on-failure") {
			return true
		}
	}
	return false
}

// unitRestartSec extracts RestartSec from the unit ("" if missing).
func unitRestartSec(content string) string {
	for _, l := range strings.Split(content, "\n") {
		f := strings.TrimSpace(l)
		if strings.HasPrefix(f, "RestartSec") {
			if _, v, ok := strings.Cut(f, "="); ok {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// execSystemctlIsEnabled queries the unit's enabled state (best
// effort: a systemctl failure does not change the file's verdict).
func execSystemctlIsEnabled() (string, error) {
	out, err := exec.Command("systemctl", "--user", "is-enabled", "scout").CombinedOutput()
	return string(out), err
}

// probeLaunchAgent reads the plist installDarwin writes (plistPath): with
// KeepAlive and restart-on-failure semantics (SuccessfulExit=false).
func probeLaunchAgent() SupervisionInfo {
	plist, err := plistPath()
	if err != nil {
		return SupervisionInfo{Err: err.Error()}
	}
	if _, rerr := os.Stat(plist); rerr != nil {
		return SupervisionInfo{Probed: true, Detail: "no LaunchAgent in " + filepath.Dir(plist) + ": no autostart nor restart (run `scout install`)"}
	}
	b, rerr := os.ReadFile(plist)
	if rerr != nil {
		return SupervisionInfo{Installed: true, Detail: "plist " + plist + " present (unreadable: " + rerr.Error() + ")"}
	}
	content := string(b)
	if !strings.Contains(content, "<key>KeepAlive</key>") {
		return SupervisionInfo{Probed: true, Installed: true, Detail: "plist " + plist + " WITHOUT KeepAlive: reinstall with `scout install` so the daemon relaunches itself"}
	}
	if !strings.Contains(content, "<key>SuccessfulExit</key><false/>") {
		return SupervisionInfo{Probed: true, Installed: true, Restart: true, Detail: "plist " + plist + " with total KeepAlive (also repeats clean exits) — reinstall with `scout install` for the restart-on-failure semantics"}
	}
	return SupervisionInfo{Probed: true, Installed: true, Restart: true, Detail: "plist " + plist + " with KeepAlive (SuccessfulExit=false: if the daemon dies, launchd relaunches it)"}
}
