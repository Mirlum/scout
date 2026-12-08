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
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf16"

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

// Constantes de SUPERVISIÓN (Encargo 6, req 4): la tarea de install lleva
// reinicio automático — si el daemon muere de forma abrupta (crash, pánico,
// kill -9), el Programador lo relanza. DOS piezas, con hallazgo empírico del
// host (medido antes de implementar):
//
//   - RestartOnFailure (Count/Interval): solo cubre fallos de ARRANQUE de la
//     tarea — VERIFICADO en el host que un exit code ≠ 0 del programa NO lo
//     dispara (Last Result 1 y el Programa NO relanza: es el comportamiento
//     documentado del Programador, no un bug local).
//   - Repetición del trigger (cada supervisionRepetitionMin, indefinida) +
//     MultipleInstances IgnoreNew: la pieza que SÍ relanza — con el daemon
//     vivo cada repaso no hace nada (instancia en ejecución); con el daemon
//     muerto el próximo repaso lo arranca. VERIFICADO en el host: proceso
//     asesinado con taskkill /F → nuevo PID del mismo exe a los ~40 s.
const (
	supervisionRestartCount       = 3
	supervisionRestartIntervalMin = 1
	supervisionRepetitionMin      = 1
)

// psRestartSettingsScript devuelve el New-ScheduledTaskSettingsSet con la
// supervisión básica (cadena PURA, testeable; vía fallback cuando el
// re-registro por XML no está disponible): RestartCount/RestartInterval +
// ExecutionTimeLimit PT0S (SIN tope de 72h — un daemon que corre indefinido
// no debe que lo mate el Programador: eso era morir en silencio).
func psRestartSettingsScript() string {
	return fmt.Sprintf(
		"New-ScheduledTaskSettingsSet -RestartCount %d -RestartInterval (New-TimeSpan -Minutes %d) -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries",
		supervisionRestartCount, supervisionRestartIntervalMin)
}

// applyRestartSettings aplica la supervisión básica a la tarea ya creada
// (Set-ScheduledTask; argv puro vía -EncodedCommand — jamás cmd.exe, §2.1.2).
// Ruta de FALLBACK: cubre RestartOnFailure (fallos de arranque) pero NO el
// repaso por repetición (el cmdlet no acepta una RepetitionDuration
// indefinida — medido: "value which is incorrectly formatted or out of
// range" con TimeSpan.MaxValue).
func applyRestartSettings(taskName string) error {
	script := "$s = " + psRestartSettingsScript() + "; Set-ScheduledTask -TaskName '" + psQuote(taskName) + "' -Settings $s | Out-Null"
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(script)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, truncate(strings.TrimSpace(string(out)), 200))
	}
	return nil
}

// applySupervisionXML es la vía PRINCIPAL de la supervisión (Encargo 6,
// req 4): lee la definición XML de la tarea (schtasks /Query /XML), la
// PARCHEA con patchSupervisionXML (puro, golden-testeado) y la re-registra
// con schtasks /Create /XML (argv-lista, §2.1.2). Idempotente: si la tarea
// ya lleva la supervisión, no cambia nada.
func applySupervisionXML(taskName string) error {
	xml, err := taskDefinitionXML(taskName)
	if err != nil {
		return err
	}
	patched := patchSupervisionXML(xml)
	if patched == xml {
		return nil // ya supervisada (reinstalación idempotente)
	}
	tmp, err := os.CreateTemp("", "agentwatch-task-*.xml")
	if err != nil {
		return err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if err := writeUTF16LEBOM(tmp, patched); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	out, err := exec.Command("schtasks", "/Create", "/TN", taskName, "/XML", path, "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("schtasks /XML: %v: %s", err, truncate(strings.TrimSpace(string(out)), 200))
	}
	return nil
}

// writeUTF16LEBOM escribe s como UTF-16LE con BOM (el formato que schtasks
// exige en /XML, igual que su propia salida /Query /XML).
func writeUTF16LEBOM(f *os.File, s string) error {
	buf := make([]byte, 0, 2*len(s)+2)
	buf = append(buf, 0xFF, 0xFE) // BOM UTF-16LE
	for _, r := range utf16.Encode([]rune(s)) {
		buf = binary.LittleEndian.AppendUint16(buf, r)
	}
	_, err := f.Write(buf)
	return err
}

// decodeTaskXML decodifica la salida de schtasks /Query /XML (UTF-16LE con
// BOM; fallback UTF-8/ASCII si no trae BOM).
func decodeTaskXML(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		raw := make([]uint16, 0, (len(b)-2)/2)
		for i := 2; i+1 < len(b); i += 2 {
			raw = append(raw, binary.LittleEndian.Uint16(b[i:]))
		}
		return strings.TrimSpace(string(utf16.Decode(raw)))
	}
	return strings.TrimSpace(string(b))
}

// patchSupervisionXML (Encargo 6, req 4 — FUNCIÓN PURA, golden-testeada):
// sobre la definición XML que exporta el Programador aplica:
//
//   - <ExecutionTimeLimit>PT0S</ExecutionTimeLimit> — sin tope de 72 h que
//     mataría al daemon en ejecución (morir en silencio por el Programador).
//   - <MultipleInstancesPolicy>IgnoreNew — el doble arranque queda en el
//     lock (C2) y el repaso no crea segundas instancias. FORZADO (revisión
//     del Encargo 6): un XML preexistente con la política OPUESTA
//     (Parallel) se reemplaza, par del reemplazo de ExecutionTimeLimit —
//     el parche deja de ser frágil ante un XML que ya la traía.
//   - <DisallowStartIfOnBatteries>false + <StopIfGoingOnBatteries>false —
//     una laptop con batería no deja al daemon sin arrancar.
//   - <StartWhenAvailable>true — un repaso perdido se ejecuta en cuanto
//     pueda (la sesión se reconecta).
//   - <RestartOnFailure><Interval>PT1M</Interval><Count>3</Count> — fallos
//     de ARRANQUE de la tarea (el exit code del programa NO lo dispara:
//     medido; ver constantes).
//   - <Repetition><Interval>PT1M</Interval><StopAtDurationEnd>false en el
//     PRIMER trigger — el repaso que relanza al daemon muerto (la pieza
//     verificada; el logon trigger repite cada minuto INDEFINIDO).
//
// Idempotente: sobre un XML ya parcheado NO cambia nada (devuelve igual).
func patchSupervisionXML(xml string) string {
	patched := reExecutionTimeLimit.ReplaceAllString(xml,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`)
	patched = reDisallowBatteries.ReplaceAllString(patched,
		`<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>`)
	patched = reStopBatteries.ReplaceAllString(patched,
		`<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>`)
	// Revisión del Encargo 6: reemplazo INCONDICIONAL (par del
	// ExecutionTimeLimit) — un XML preexistente con Parallel (la política
	// opuesta: segundas instancias, rompe C2) se fuerza a IgnoreNew. Sobre
	// un IgnoreNew ya aplicado el reemplazo es idempotente.
	patched = reMultipleInstances.ReplaceAllString(patched,
		`<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>`)
	if !strings.Contains(patched, "<StartWhenAvailable>") {
		patched = strings.Replace(patched, "</Settings>",
			`<StartWhenAvailable>true</StartWhenAvailable></Settings>`, 1)
	} else {
		patched = reStartWhenAvailable.ReplaceAllString(patched,
			`<StartWhenAvailable>true</StartWhenAvailable>`)
	}
	if !strings.Contains(patched, "<MultipleInstancesPolicy>") {
		patched = strings.Replace(patched, "</Settings>",
			`<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy></Settings>`, 1)
	}
	if !strings.Contains(patched, "<RestartOnFailure>") {
		patched = strings.Replace(patched, "</Settings>",
			fmt.Sprintf(`<RestartOnFailure><Interval>PT%dM</Interval><Count>%d</Count></RestartOnFailure></Settings>`,
				supervisionRestartIntervalMin, supervisionRestartCount), 1)
	}
	// El repaso (repetición) va en el PRIMER trigger del XML.
	if !strings.Contains(patched, "<Repetition>") {
		for _, tag := range []string{"<LogonTrigger>", "<TimeTrigger>", "<CalendarTrigger>", "<BootTrigger>"} {
			if strings.Contains(patched, tag) {
				patched = strings.Replace(patched, tag,
					tag+fmt.Sprintf(`<Repetition><Interval>PT%dM</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition>`, supervisionRepetitionMin), 1)
				break
			}
		}
	}
	return patched
}

// Regexes del parche (los elementos tienen forma fija en el XML exportado).
var (
	reExecutionTimeLimit = regexp.MustCompile(`<ExecutionTimeLimit>[^<]*</ExecutionTimeLimit>`)
	reDisallowBatteries  = regexp.MustCompile(`<DisallowStartIfOnBatteries>[^<]*</DisallowStartIfOnBatteries>`)
	reStopBatteries      = regexp.MustCompile(`<StopIfGoingOnBatteries>[^<]*</StopIfGoingOnBatteries>`)
	reStartWhenAvailable = regexp.MustCompile(`<StartWhenAvailable>[^<]*</StartWhenAvailable>`)
	// Revisión del Encargo 6: Parallel → IgnoreNew (la política previa se
	// reemplaza, no se respeta: Parallel rompe C2).
	reMultipleInstances = regexp.MustCompile(`<MultipleInstancesPolicy>[^<]*</MultipleInstancesPolicy>`)
)

// parseRepetitionIntervalXML extrae el Interval de la Repetición del trigger
// ("" si no hay repaso). Los <RestartOnIdle> de IdleSettings son otra etiqueta.
func parseRepetitionIntervalXML(xml string) string {
	i := strings.Index(xml, "<Repetition>")
	if i < 0 {
		return ""
	}
	block := xml[i+len("<Repetition>"):]
	if j := strings.Index(block, "</Repetition>"); j >= 0 {
		block = block[:j]
	}
	return xmlFirstValue(block, "<Interval>")
}

// autostartInstall crea (o recrea, idempotente) la tarea programada DEL
// USUARIO: schtasks como subprocess argv-lista (§2.1.2: jamás shell string),
// ONLOGON + RL LIMITED, sin /RU SYSTEM — jamás elevación (§1.4). Encargo 6
// (req 4): tras crearla se aplica el REINICIO AUTOMÁTICO al fallar
// (applyRestartSettings): si el daemon muere, la tarea lo relanza al minuto
// (hasta supervisionRestartCount intentos por arranque fallido).
//
// Fallback honesto: `schtasks /SC ONLOGON` exige elevación en hosts donde el
// trigger de logon de un usuario estándar se deniega (medido: "Access is
// denied" para usuario limitado). El fallback NO eleva y NO cambia de
// mecanismo: Register-ScheduledTask con trigger AtLogOn del PROPIO usuario
// (misma tarea programada de usuario, principal limitado por defecto) y la
// MISMA configuración de supervisión (RestartCount/RestartInterval). Si
// también falla → FAIL con la alternativa manual.
func autostartInstall(b *checkBuilder, exe, taskName string) {
	existed := taskExists(taskName)
	args := schtasksCreateArgs(taskName, exe)
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err == nil {
		// Encargo 6 (req 4): supervisión sobre la tarea recién creada — la
		// vía XML (repetición + RestartOnFailure + PT0S). Un fallo aquí NO
		// tira la instalación: la tarea existe; el peor caso es WARN
		// honesto (sin una pieza), jamás FAIL silencioso.
		state, detail := supervisionApplied(taskName)
		b.add("install", "supervisión (reinicio)", state, detail)
		if existed {
			b.add("install", "tarea programada", CheckWARN, fmt.Sprintf("la tarea %q ya existía: recreada/actualizada con /F (idempotente) — ONLOGON, RL LIMITED, SIN /RU SYSTEM (§1.4: sin elevación)", taskName))
			return
		}
		b.add("install", "tarea programada", CheckOK, fmt.Sprintf("tarea %q del USUARIO creada vía schtasks: ONLOGON, RL LIMITED, sin /RU SYSTEM (§1.4)", taskName))
		return
	}
	// Fallback sin elevación (mismo mecanismo, trigger de logon del propio
	// usuario). El script va por -EncodedCommand (sin cmd.exe ni quoting).
	script := "$a = New-ScheduledTaskAction -Execute '" + psQuote(exe) + "' -Argument 'watch'; " +
		"$t = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME; " +
		"$s = " + psRestartSettingsScript() + "; " +
		"Register-ScheduledTask -TaskName '" + psQuote(taskName) + "' -Action $a -Trigger $t -Settings $s -Force | Out-Null"
	out2, err2 := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(script)).CombinedOutput()
	if err2 != nil {
		b.add("install", "tarea programada", CheckFAIL, fmt.Sprintf(
			"schtasks /Create: %v: %s; fallback Register-ScheduledTask: %v: %s — crea la tarea a mano (GUI: \"solo cuando TU usuario esté conectado\", acción \"%s\" watch; o Register-ScheduledTask con trigger -AtLogOn -User $env:USERNAME); §1.4: NUNCA /RU SYSTEM ni elevación",
			err, truncate(strings.TrimSpace(string(out)), 160), err2, truncate(strings.TrimSpace(string(out2)), 160), exe))
		return
	}
	// Encargo 6 (req 4): la misma supervisión sobre la tarea del fallback.
	state, detail := supervisionApplied(taskName)
	b.add("install", "supervisión (reinicio)", state, detail)
	if existed {
		b.add("install", "tarea programada", CheckWARN, fmt.Sprintf("la tarea %q ya existía: recreada/actualizada (idempotente) vía Register-ScheduledTask (schtasks /SC ONLOGON fue denegado sin elevación) — trigger AtLogOn de TU usuario, principal limitado, sin /RU SYSTEM (§1.4)", taskName))
		return
	}
	b.add("install", "tarea programada", CheckOK, fmt.Sprintf("tarea %q del USUARIO creada vía Register-ScheduledTask (schtasks /SC ONLOGON fue denegado sin elevación en este host): trigger AtLogOn de TU usuario, principal limitado, sin /RU SYSTEM (§1.4)", taskName))
}

// supervisionApplied aplica la supervisión (vía XML principal; si no está
// disponible, Set-ScheduledTask de fallback) y devuelve el estado HONESTO
// para el paso de install — la tarea queda creada SIEMPRE: el peor caso es
// WARN (sin una pieza), jamás FAIL silencioso.
func supervisionApplied(taskName string) (CheckState, string) {
	if err := applySupervisionXML(taskName); err == nil {
		return CheckOK, fmt.Sprintf("reinicio automático aplicado vía XML: si el daemon muere, la tarea lo relanza (repaso cada %d min + RestartOnFailure %d×%d min al fallo de arranque; sin tope de 72 h)",
			supervisionRepetitionMin, supervisionRestartCount, supervisionRestartIntervalMin)
	}
	if err := applyRestartSettings(taskName); err == nil {
		return CheckWARN, fmt.Sprintf("reinicio automático aplicado vía Set-ScheduledTask (RestartOnFailure %d×%d min + sin tope de 72 h) — SIN el repaso por repetición (el re-registro XML no estuvo disponible): si el daemon muere de forma abrupta, reinstala para aplicarlo completo", supervisionRestartCount, supervisionRestartIntervalMin)
	}
	return CheckWARN, "la tarea quedó creada pero SIN reinicio automático (ni vía XML ni vía Set-ScheduledTask): reinstala para aplicarlo — hasta entonces, si el daemon muere NO se relanza solo"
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
