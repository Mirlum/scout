//go:build windows

// Instalación por USUARIO en Windows (§1.4: NUNCA un servicio del sistema que
// pida elevación):
//
//   - PATH del usuario: valor `Path` de HKCU\Environment vía
//     golang.org/x/sys/windows/registry (puro-Go, sin elevación, sin
//     [Environment]::SetEnvironmentVariable). Se preserva el TIPO del valor
//     (REG_SZ / REG_EXPAND_SZ) y no se toca NINGÚN otro entry.
//   - Tarea programada del USUARIO: `schtasks` como subprocess con
//     argv-lista (jamás interpolación de shell, §2.1.2) — /SC ONLOGON
//     /RL LIMITED, sin /RU SYSTEM.
//   - Stop del daemon: taskkill con validación previa del poseedor del lock
//     (hecha en stopDaemonStep); elegante primero, fuerza después.
package cli

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Hooks inyectables (los tests usan un almacén en memoria: NUNCA el PATH REAL
// del host, ni en lectura-escritura de test).
var (
	userPathGet = func() (raw string, expand bool, err error) {
		k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
		if err != nil {
			if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
				return "", false, nil // sin valor Path: PATH vacío (se crea como REG_SZ)
			}
			return "", false, fmt.Errorf("registry: abriendo HKCU\\Environment: %w", err)
		}
		defer k.Close()
		v, t, err := k.GetStringValue("Path")
		if err != nil {
			if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
				return "", false, nil
			}
			return "", false, fmt.Errorf("registry: leyendo Path de HKCU\\Environment: %w", err)
		}
		return v, t == registry.EXPAND_SZ, nil
	}
	userPathSet = func(raw string, expand bool) error {
		k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("registry: abriendo HKCU\\Environment para escribir: %w", err)
		}
		defer k.Close()
		if expand {
			return k.SetExpandStringValue("Path", raw)
		}
		return k.SetStringValue("Path", raw)
	}
)

// userPathInstall añade la carpeta del binario al PATH del USUARIO (no
// duplica; preserva el tipo del valor del registro).
func userPathInstall(dir string) (changed bool, detail string, err error) {
	raw, expand, err := userPathGet()
	if err != nil {
		return false, "", err
	}
	if userPathHasEntry(raw, dir) {
		return false, fmt.Sprintf("%s ya está en el PATH de usuario (HKCU\\Environment): sin cambios", dir), nil
	}
	// Si el valor es REG_EXPAND_SZ se anota con %VAR% (portable); si es
	// REG_SZ, literal (un %VAR% ahí quedaría sin expandir).
	entry := dir
	if expand {
		entry = `%LOCALAPPDATA%\agentwatch-bin`
	}
	if err := userPathSet(userPathAppendEntry(raw, entry), expand); err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf("añadida al PATH de USUARIO (HKCU\\Environment): %s — sin elevación; el PATH nuevo vale al reabrir el terminal", dir), nil
}

// userPathHas: ¿la carpeta está en el PATH del usuario?
func userPathHas(dir string) bool {
	raw, _, err := userPathGet()
	if err != nil {
		return false
	}
	return userPathHasEntry(raw, dir)
}

// userPathRemove quita del PATH del USUARIO SOLO el entry de la carpeta del
// binario (jamás limpiar el PATH entero). No-op idempotente si no está.
func userPathRemove(dir string) (removed bool, detail string, err error) {
	raw, expand, err := userPathGet()
	if err != nil {
		return false, "", err
	}
	newRaw, removed := userPathWithoutEntry(raw, dir)
	if !removed {
		return false, fmt.Sprintf("%s no estaba en el PATH de usuario: sin cambios (idempotente)", dir), nil
	}
	if err := userPathSet(newRaw, expand); err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf("quitado del PATH de usuario SOLO el entry %s (el resto del PATH intacto)", dir), nil
}

// ---------------------------------------------------------------- tarea programada

// autostartInstall crea (o recrea, idempotente) la tarea programada DEL
// USUARIO: schtasks como subprocess argv-lista (§2.1.2: jamás shell string),
// ONLOGON + RL LIMITED, sin /RU SYSTEM — jamás elevación (§1.4).
//
// Fallback honesto: `schtasks /SC ONLOGON` exige elevación en hosts donde el
// trigger de logon de un usuario estándar se deniega (medido: "Access is
// denied" para usuario limitado). El fallback NO eleva y NO cambia de
// mecanismo: Register-ScheduledTask con trigger AtLogOn del PROPIO usuario
// (misma tarea programada de usuario, principal limitado por defecto). Si
// también falla → FAIL con la alternativa manual.
func autostartInstall(b *checkBuilder, exe, taskName string) {
	existed := taskExists(taskName)
	args := schtasksCreateArgs(taskName, exe)
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err == nil {
		if existed {
			b.add("install", "tarea programada", CheckWARN, fmt.Sprintf("la tarea %q ya existía: recreada/actualizada con /F (idempotente) — ONLOGON, RL LIMITED, SIN /RU SYSTEM (§1.4: sin elevación)", taskName))
			return
		}
		b.add("install", "tarea programada", CheckOK, fmt.Sprintf("tarea %q del USUARIO creada vía schtasks: ONLOGON, RL LIMITED, sin /RU SYSTEM (§1.4) — ejecuta \"%s\" watch al iniciar tu sesión", taskName, exe))
		return
	}
	// Fallback sin elevación (mismo mecanismo, trigger de logon del propio
	// usuario). El script va por -EncodedCommand (sin cmd.exe ni quoting).
	script := "$a = New-ScheduledTaskAction -Execute '" + psQuote(exe) + "' -Argument 'watch'; " +
		"$t = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME; " +
		"Register-ScheduledTask -TaskName '" + psQuote(taskName) + "' -Action $a -Trigger $t -Force | Out-Null"
	out2, err2 := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(script)).CombinedOutput()
	if err2 != nil {
		b.add("install", "tarea programada", CheckFAIL, fmt.Sprintf(
			"schtasks /Create: %v: %s; fallback Register-ScheduledTask: %v: %s — crea la tarea a mano (GUI: \"solo cuando TU usuario esté conectado\", acción \"%s\" watch; o Register-ScheduledTask con trigger -AtLogOn -User $env:USERNAME); §1.4: NUNCA /RU SYSTEM ni elevación",
			err, truncate(strings.TrimSpace(string(out)), 160), err2, truncate(strings.TrimSpace(string(out2)), 160), exe))
		return
	}
	if existed {
		b.add("install", "tarea programada", CheckWARN, fmt.Sprintf("la tarea %q ya existía: recreada/actualizada (idempotente) vía Register-ScheduledTask (schtasks /SC ONLOGON fue denegado sin elevación) — trigger AtLogOn de TU usuario, principal limitado, sin /RU SYSTEM (§1.4)", taskName))
		return
	}
	b.add("install", "tarea programada", CheckOK, fmt.Sprintf("tarea %q del USUARIO creada vía Register-ScheduledTask (schtasks /SC ONLOGON fue denegado sin elevación en este host): trigger AtLogOn de TU usuario, principal limitado, sin /RU SYSTEM (§1.4) — ejecuta \"%s\" watch al iniciar tu sesión", taskName, exe))
}

// psQuote escapa para un literal single-quoted de PowerShell (' → ”).
func psQuote(s string) string { return strings.ReplaceAll(s, "'", "''") }

// psEncoded codifica un script como -EncodedCommand (UTF-16LE base64):
// argv-lista, sin cmd.exe y sin problemas de quoting.
func psEncoded(script string) string {
	return base64.StdEncoding.EncodeToString(utf16LE(script))
}

func utf16LE(s string) []byte {
	runes := []rune(s)
	b := make([]byte, 2*len(runes))
	for i, r := range runes {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(r))
	}
	return b
}

func taskExists(taskName string) bool {
	args := schtasksQueryArgs(taskName)
	return exec.Command(args[0], args[1:]...).Run() == nil
}

func autostartPresent(taskName string) bool {
	return taskExists(taskName)
}

func autostartRemove(b *checkBuilder, taskName string) {
	if !taskExists(taskName) {
		b.add("uninstall", "tarea programada", CheckINFO, fmt.Sprintf("sin tarea %q (idempotente)", taskName))
		return
	}
	args := schtasksDeleteArgs(taskName)
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		b.add("uninstall", "tarea programada", CheckFAIL, fmt.Sprintf("schtasks /Delete: %v: %s", err, truncate(strings.TrimSpace(string(out)), 240)))
		return
	}
	b.add("uninstall", "tarea programada", CheckOK, fmt.Sprintf("tarea %q eliminada (schtasks /Delete /F)", taskName))
}

// ---------------------------------------------------------------- stop del daemon

// stopDaemonPID: intento ELEGANTE (taskkill sin /F envía WM_CLOSE; un proceso
// de consola desatachado puede ignorarlo — el caller verifica el lock y solo
// entonces fuerza).
func stopDaemonPID(pid int) error {
	out, err := exec.Command("taskkill", "/PID", strconv.Itoa(pid)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("taskkill: %v: %s", err, truncate(strings.TrimSpace(string(out)), 160))
	}
	return nil
}

func forceKillDaemonPID(pid int) error {
	out, err := exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("taskkill /F: %v: %s", err, truncate(strings.TrimSpace(string(out)), 160))
	}
	return nil
}

// ---------------------------------------------------------------- run-now

// startWatchDetached lanza `<exe> watch` desatachado (sin consola nueva ni
// grupo del instalador) y no espera: el daemon queda en background.
func startWatchDetached(exe string) error {
	cmd := exec.Command(exe, "watch")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

// ---------------------------------------------------------------- elevación (§1.4)

func processIsElevated() (bool, error) {
	t, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return false, err
	}
	defer t.Close()
	return t.IsElevated(), nil
}
