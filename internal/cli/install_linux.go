//go:build linux

// Arranque automático por USUARIO en Linux (§1.4): unidad `systemd --user`
// (plantilla del README) + `systemctl --user daemon-reload` + `enable --now`.
// Sin systemd --user disponible → warning honesto (la unidad queda escrita;
// no se inventa un supervisor alternativo). Jamás elevación.
package cli

import (
	"fmt"
	"os"
	"os/exec"
)

// ---------------------------------------------------------------- autostart (trío por OS)

// autostartInstall (Linux): unidad systemd --user.
func autostartInstall(b *checkBuilder, exe string, _ string) { linuxUnitInstall(b, exe) }

// autostartPresent: ¿la unidad existe?
func autostartPresent(string) bool {
	p, err := unitPath()
	return err == nil && fileExists(p)
}

// autostartRemove: desactivar + borrar la unidad.
func autostartRemove(b *checkBuilder, _ string) { linuxUnitRemove(b) }

// linuxUnitInstall escribe la unidad (helper común POSIX) y la activa con
// systemctl --user. Sin systemd --user disponible → warning honesto (la
// unidad queda escrita; no se inventa un supervisor alternativo, §1.4).
func linuxUnitInstall(b *checkBuilder, exe string) {
	unit := writeAutostartPOSIX(b, exe)
	if unit == "" {
		return
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		b.add("install", "systemctl --user", CheckWARN, "systemd --user NO disponible en este entorno: el arranque automático NO quedó activo (la unidad ya está escrita) — habilita a mano con `systemctl --user daemon-reload && systemctl --user enable --now agentwatch` (§1.4: no se inventa un supervisor alternativo)")
		return
	}
	for _, args := range [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", "--now", "agentwatch"},
	} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			b.add("install", "systemctl --user", CheckWARN, fmt.Sprintf("systemctl %v falló: %v: %s — habilita a mano con `systemctl --user enable --now agentwatch` (la unidad ya está escrita)", args, err, truncate(string(out), 200)))
			return
		}
	}
	b.add("install", "systemctl --user", CheckOK, "systemctl --user daemon-reload + enable --now agentwatch (sin elevación)")
}

// linuxUnitRemove desactiva la unidad (idempotente) y borra el archivo.
func linuxUnitRemove(b *checkBuilder) {
	unit, err := unitPath()
	if err != nil {
		b.add("uninstall", "unidad systemd --user", CheckFAIL, err.Error())
		return
	}
	if !fileExists(unit) {
		b.add("uninstall", "unidad systemd --user", CheckINFO, "sin unidad en "+unit+" (idempotente)")
		return
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		// Best-effort: disable --now ANTES de borrar el archivo; un fallo se
		// reporta pero no impide borrar la unidad (el usuario la pidió fuera).
		if out, err := exec.Command("systemctl", "--user", "disable", "--now", "agentwatch").CombinedOutput(); err != nil {
			b.add("uninstall", "unidad systemd --user", CheckWARN, fmt.Sprintf("systemctl --user disable --now: %v: %s — se borra la unidad igualmente (verifica que no quede un `agentwatch watch` vivo: `agentwatch status`)", err, truncate(string(out), 200)))
		}
	}
	if err := os.Remove(unit); err != nil {
		b.add("uninstall", "unidad systemd --user", CheckFAIL, fmt.Sprintf("borrando %s: %v", unit, err))
		return
	}
	b.add("uninstall", "unidad systemd --user", CheckOK, "unidad systemd --user desactivada y borrada: "+unit)
}
