//go:build darwin

// Per-USER autostart on macOS (§1.4): LaunchAgent
// (~/Library/LaunchAgents/com.scout.plist, the README's skeleton with
// RunAtLoad/KeepAlive) + `launchctl load`. No launchctl available → honest
// warning with the manual steps. Never elevation (never /Library/LaunchDaemons).
package cli

import (
	"fmt"
	"os"
	"os/exec"
)

// ---------------------------------------------------------------- autostart (per-OS trio)

// autostartInstall (macOS): LaunchAgent.
func autostartInstall(b *checkBuilder, exe string, _ string) { darwinAgentInstall(b, exe) }

// autostartPresent: does the plist exist?
func autostartPresent(string) bool {
	p, err := plistPath()
	return err == nil && fileExists(p)
}

// autostartRemove: unload + delete the plist.
func autostartRemove(b *checkBuilder, _ string) { darwinAgentRemove(b) }

// darwinAgentInstall writes the plist (common POSIX helper) and loads it
// with launchctl. No launchctl available → honest warning with the manual
// steps. Never elevation (never /Library/LaunchDaemons).
func darwinAgentInstall(b *checkBuilder, exe string) {
	plist := writeAutostartPOSIX(b, exe)
	if plist == "" {
		return
	}
	if _, err := exec.LookPath("launchctl"); err != nil {
		b.add("install", "launchctl", CheckWARN, "launchctl NOT available in this environment: the LaunchAgent did NOT load (the plist is already written) — load it by hand with `launchctl load ~/Library/LaunchAgents/com.scout.plist`")
		return
	}
	if out, err := exec.Command("launchctl", "load", plist).CombinedOutput(); err != nil {
		b.add("install", "launchctl", CheckWARN, fmt.Sprintf("launchctl load: %v: %s — load it by hand with `launchctl load %s` (the plist is already written)", err, truncate(string(out), 200), plist))
		return
	}
	b.add("install", "launchctl", CheckOK, "launchctl load ok (RunAtLoad starts the daemon when your session starts)")
}

// darwinAgentRemove unloads the LaunchAgent (idempotent) and deletes the plist.
func darwinAgentRemove(b *checkBuilder) {
	plist, err := plistPath()
	if err != nil {
		b.add("uninstall", "LaunchAgent", CheckFAIL, err.Error())
		return
	}
	if !fileExists(plist) {
		b.add("uninstall", "LaunchAgent", CheckINFO, "no plist at "+plist+" (idempotent)")
		return
	}
	if _, err := exec.LookPath("launchctl"); err == nil {
		// Best effort: unload BEFORE deleting the file; a failure is reported
		// but does not prevent deleting the plist.
		if out, err := exec.Command("launchctl", "unload", plist).CombinedOutput(); err != nil {
			b.add("uninstall", "LaunchAgent", CheckWARN, fmt.Sprintf("launchctl unload: %v: %s — the plist is deleted anyway (check that no `scout watch` stays alive: `scout status`)", err, truncate(string(out), 200)))
		}
	}
	if err := os.Remove(plist); err != nil {
		b.add("uninstall", "LaunchAgent", CheckFAIL, fmt.Sprintf("deleting %s: %v", plist, err))
		return
	}
	b.add("uninstall", "LaunchAgent", CheckOK, "LaunchAgent unloaded and plist deleted: "+plist)
}
