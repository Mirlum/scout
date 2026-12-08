//go:build !windows

// Supervisión en POSIX (Encargo 6, req 4): `service status` consulta el
// mecanismo que `install` ya escribe — Linux: la unidad systemd --user con
// Restart=on-failure (+ RestartSec); macOS: el LaunchAgent con KeepAlive
// (SuccessfulExit=false: se relanza solo si el daemon terminó ≠ 0). Otros OS:
// sondeo no soportado, honesto. La EJECUCIÓN real de systemctl/launchctl
// queda [A VERIFICAR por CI]; los archivos SÍ se leen aquí.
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
		return SupervisionInfo{Err: "supervisión no soportada en este OS (" + runtime.GOOS + ")"}
	}
}

// probeSystemdUnit lee la unidad que installLinux escribe (unitPath, sin
// systemctl): Installed = el archivo existe; Restart = declara
// Restart=on-failure. El estado enabled lo consulta systemctl SI está
// disponible (mejor esfuerzo: un fallo no cambia el veredicto).
func probeSystemdUnit() SupervisionInfo {
	unit, err := unitPath()
	if err != nil {
		return SupervisionInfo{Err: err.Error()}
	}
	b, rerr := os.ReadFile(unit)
	if rerr != nil {
		return SupervisionInfo{Sondeada: true, Detail: "sin unidad systemd --user en " + unit + ": sin arranque automático ni reinicio (corre `agentwatch install`)"}
	}
	content := string(b)
	if !unitHasRestartOnFailure(content) {
		return SupervisionInfo{Sondeada: true, Installed: true, Detail: "unidad " + unit + " SIN Restart=on-failure: reinstala con `agentwatch install` para que el daemon se relanze solo"}
	}
	detail := "unidad " + unit + " con Restart=on-failure"
	if sec := unitRestartSec(content); sec != "" {
		detail += " (RestartSec=" + sec + ": si el daemon muere, systemd lo relanza)"
	} else {
		detail += " (si el daemon muere, systemd lo relanza)"
	}
	if out, eerr := execSystemctlIsEnabled(); eerr == nil {
		state := strings.TrimSpace(out)
		if state != "" && state != "enabled" {
			detail += " — estado: " + state
		}
	}
	return SupervisionInfo{Sondeada: true, Installed: true, Restart: true, Detail: detail}
}

// unitHasRestartOnFailure: ¿la [Service] declara Restart=on-failure? (match
// por línea, tolerante a espacios).
func unitHasRestartOnFailure(content string) bool {
	for _, l := range strings.Split(content, "\n") {
		f := strings.TrimSpace(l)
		if strings.HasPrefix(f, "Restart") && strings.Contains(f, "on-failure") {
			return true
		}
	}
	return false
}

// unitRestartSec extrae RestartSec de la unidad ("" si falta).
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

// execSystemctlIsEnabled consulta el estado enabled de la unidad (mejor
// esfuerzo: un fallo de systemctl no cambia el veredicto del archivo).
func execSystemctlIsEnabled() (string, error) {
	out, err := exec.Command("systemctl", "--user", "is-enabled", "agentwatch").CombinedOutput()
	return string(out), err
}

// probeLaunchAgent lee el plist que installDarwin escribe (plistPath): con
// KeepAlive y la semántica de reinicio al fallar (SuccessfulExit=false).
func probeLaunchAgent() SupervisionInfo {
	plist, err := plistPath()
	if err != nil {
		return SupervisionInfo{Err: err.Error()}
	}
	if _, rerr := os.Stat(plist); rerr != nil {
		return SupervisionInfo{Sondeada: true, Detail: "sin LaunchAgent en " + filepath.Dir(plist) + ": sin arranque automático ni reinicio (corre `agentwatch install`)"}
	}
	b, rerr := os.ReadFile(plist)
	if rerr != nil {
		return SupervisionInfo{Installed: true, Detail: "plist " + plist + " presente (no legible: " + rerr.Error() + ")"}
	}
	content := string(b)
	if !strings.Contains(content, "<key>KeepAlive</key>") {
		return SupervisionInfo{Sondeada: true, Installed: true, Detail: "plist " + plist + " SIN KeepAlive: reinstala con `agentwatch install` para que el daemon se relanze solo"}
	}
	if !strings.Contains(content, "<key>SuccessfulExit</key><false/>") {
		return SupervisionInfo{Sondeada: true, Installed: true, Restart: true, Detail: "plist " + plist + " con KeepAlive total (repite también salidas limpias) — reinstala con `agentwatch install` para la semántica de reinicio al fallar"}
	}
	return SupervisionInfo{Sondeada: true, Installed: true, Restart: true, Detail: "plist " + plist + " con KeepAlive (SuccessfulExit=false: si el daemon muere, launchd lo relanza)"}
}
