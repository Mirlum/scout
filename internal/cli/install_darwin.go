//go:build darwin

// Arranque automático por USUARIO en macOS (§1.4): LaunchAgent
// (~/Library/LaunchAgents/com.agentwatch.plist, esqueleto del README con
// RunAtLoad/KeepAlive) + `launchctl load`. Sin launchctl disponible → warning
// honesto con los pasos manuales. Jamás elevación (jamás /Library/LaunchDaemons).
package cli

import (
	"fmt"
	"os"
	"os/exec"
)

// ---------------------------------------------------------------- autostart (trío por OS)

// autostartInstall (macOS): LaunchAgent.
func autostartInstall(b *checkBuilder, exe string, _ string) { darwinAgentInstall(b, exe) }

// autostartPresent: ¿el plist existe?
func autostartPresent(string) bool {
	p, err := plistPath()
	return err == nil && fileExists(p)
}

// autostartRemove: descargar + borrar el plist.
func autostartRemove(b *checkBuilder, _ string) { darwinAgentRemove(b) }

// darwinAgentInstall escribe el plist (helper común POSIX) y lo carga con
// launchctl. Sin launchctl disponible → warning honesto con los pasos
// manuales. Jamás elevación (jamás /Library/LaunchDaemons).
func darwinAgentInstall(b *checkBuilder, exe string) {
	plist := writeAutostartPOSIX(b, exe)
	if plist == "" {
		return
	}
	if _, err := exec.LookPath("launchctl"); err != nil {
		b.add("install", "launchctl", CheckWARN, "launchctl NO disponible en este entorno: el LaunchAgent NO quedó cargado (el plist ya está escrito) — carga a mano con `launchctl load ~/Library/LaunchAgents/com.agentwatch.plist`")
		return
	}
	if out, err := exec.Command("launchctl", "load", plist).CombinedOutput(); err != nil {
		b.add("install", "launchctl", CheckWARN, fmt.Sprintf("launchctl load: %v: %s — carga a mano con `launchctl load %s` (el plist ya está escrito)", err, truncate(string(out), 200), plist))
		return
	}
	b.add("install", "launchctl", CheckOK, "launchctl load ok (RunAtLoad arranca el daemon al iniciar tu sesión)")
}

// darwinAgentRemove descarga el LaunchAgent (idempotente) y borra el plist.
func darwinAgentRemove(b *checkBuilder) {
	plist, err := plistPath()
	if err != nil {
		b.add("uninstall", "LaunchAgent", CheckFAIL, err.Error())
		return
	}
	if !fileExists(plist) {
		b.add("uninstall", "LaunchAgent", CheckINFO, "sin plist en "+plist+" (idempotente)")
		return
	}
	if _, err := exec.LookPath("launchctl"); err == nil {
		// Best-effort: unload ANTES de borrar el archivo; un fallo se reporta
		// pero no impide borrar el plist.
		if out, err := exec.Command("launchctl", "unload", plist).CombinedOutput(); err != nil {
			b.add("uninstall", "LaunchAgent", CheckWARN, fmt.Sprintf("launchctl unload: %v: %s — se borra el plist igualmente (verifica que no quede un `agentwatch watch` vivo: `agentwatch status`)", err, truncate(string(out), 200)))
		}
	}
	if err := os.Remove(plist); err != nil {
		b.add("uninstall", "LaunchAgent", CheckFAIL, fmt.Sprintf("borrando %s: %v", plist, err))
		return
	}
	b.add("uninstall", "LaunchAgent", CheckOK, "LaunchAgent descargado y plist borrado: "+plist)
}
