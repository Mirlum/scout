//go:build linux

// Per-USER autostart on Linux (§1.4): `systemd --user` unit (the README's
// template) + `systemctl --user daemon-reload` + `enable --now`.
// No systemd --user available → honest warning (the unit stays written;
// no alternative supervisor is invented). Never elevation.
package cli

import (
	"fmt"
	"os"
	"os/exec"
)

// ---------------------------------------------------------------- autostart (per-OS trio)

// autostartInstall (Linux): systemd --user unit.
func autostartInstall(b *checkBuilder, exe string, _ string) { linuxUnitInstall(b, exe) }

// autostartPresent: does the unit exist?
func autostartPresent(string) bool {
	p, err := unitPath()
	return err == nil && fileExists(p)
}

// autostartRemove: disable + delete the unit.
func autostartRemove(b *checkBuilder, _ string) { linuxUnitRemove(b) }

// linuxUnitInstall writes the unit (common POSIX helper) and activates it
// with systemctl --user. No systemd --user available → honest warning (the
// unit stays written; no alternative supervisor is invented, §1.4).
func linuxUnitInstall(b *checkBuilder, exe string) {
	unit := writeAutostartPOSIX(b, exe)
	if unit == "" {
		return
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		b.add("install", "systemctl --user", CheckWARN, "systemd --user NOT available in this environment: autostart did NOT become active (the unit is already written) — enable it by hand with `systemctl --user daemon-reload && systemctl --user enable --now scout` (§1.4: no alternative supervisor is invented)")
		return
	}
	for _, args := range [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", "--now", "scout"},
	} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			b.add("install", "systemctl --user", CheckWARN, fmt.Sprintf("systemctl %v failed: %v: %s — enable it by hand with `systemctl --user enable --now scout` (the unit is already written)", args, err, truncate(string(out), 200)))
			return
		}
	}
	b.add("install", "systemctl --user", CheckOK, "systemctl --user daemon-reload + enable --now scout (no elevation)")
}

// linuxUnitRemove deactivates the unit (idempotent) and deletes the file.
func linuxUnitRemove(b *checkBuilder) {
	unit, err := unitPath()
	if err != nil {
		b.add("uninstall", "systemd --user unit", CheckFAIL, err.Error())
		return
	}
	if !fileExists(unit) {
		b.add("uninstall", "systemd --user unit", CheckINFO, "no unit at "+unit+" (idempotent)")
		return
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		// Best effort: disable --now BEFORE deleting the file; a failure is
		// reported but does not prevent deleting the unit (the user asked for
		// it out).
		if out, err := exec.Command("systemctl", "--user", "disable", "--now", "scout").CombinedOutput(); err != nil {
			b.add("uninstall", "systemd --user unit", CheckWARN, fmt.Sprintf("systemctl --user disable --now: %v: %s — the unit is deleted anyway (check that no `scout watch` stays alive: `scout status`)", err, truncate(string(out), 200)))
		}
	}
	if err := os.Remove(unit); err != nil {
		b.add("uninstall", "systemd --user unit", CheckFAIL, fmt.Sprintf("deleting %s: %v", unit, err))
		return
	}
	b.add("uninstall", "systemd --user unit", CheckOK, "systemd --user unit disabled and deleted: "+unit)
}
