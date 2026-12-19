//go:build windows

// Per-USER install on Windows (§1.4: NEVER a system service that
// requests elevation):
//
//   - the USER's PATH: the `Path` value of HKCU\Environment via
//     golang.org/x/sys/windows/registry (pure Go, no elevation, no
//     [Environment]::SetEnvironmentVariable). The value's TYPE is
//     preserved (REG_SZ / REG_EXPAND_SZ) and NO other entry is touched.
//   - the USER's scheduled task: `schtasks` as a subprocess with an
//     argv-list (never shell interpolation, §2.1.2) — /SC ONLOGON
//     /RL LIMITED, no /RU SYSTEM.
//   - daemon stop: taskkill with prior validation of the lock holder
//     (done in stopDaemonStep); graceful first, force afterwards.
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

// Injectable hooks (the tests use an in-memory store: NEVER the host's REAL
// PATH, not even in read-write of a test).
var (
	userPathGet = func() (raw string, expand bool, err error) {
		k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
		if err != nil {
			if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
				return "", false, nil // no Path value: empty PATH (created as REG_SZ)
			}
			return "", false, fmt.Errorf("registry: opening HKCU\\Environment: %w", err)
		}
		defer k.Close()
		v, t, err := k.GetStringValue("Path")
		if err != nil {
			if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
				return "", false, nil
			}
			return "", false, fmt.Errorf("registry: reading Path from HKCU\\Environment: %w", err)
		}
		return v, t == registry.EXPAND_SZ, nil
	}
	userPathSet = func(raw string, expand bool) error {
		k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("registry: opening HKCU\\Environment to write: %w", err)
		}
		defer k.Close()
		if expand {
			return k.SetExpandStringValue("Path", raw)
		}
		return k.SetStringValue("Path", raw)
	}
)

// userPathInstall adds the binary's folder to the USER's PATH (does not
// duplicate; preserves the registry value's type).
func userPathInstall(dir string) (changed bool, detail string, err error) {
	raw, expand, err := userPathGet()
	if err != nil {
		return false, "", err
	}
	if userPathHasEntry(raw, dir) {
		return false, fmt.Sprintf("%s already in the user PATH (HKCU\\Environment): no changes", dir), nil
	}
	// If the value is REG_EXPAND_SZ it is written with %VAR% (portable); if it is
	// REG_SZ, literal (a %VAR% there would stay unexpanded).
	entry := dir
	if expand {
		entry = `%LOCALAPPDATA%\scout-bin`
	}
	if err := userPathSet(userPathAppendEntry(raw, entry), expand); err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf("added to the USER PATH (HKCU\\Environment): %s — no elevation; the new PATH takes effect when the terminal is reopened", dir), nil
}

// userPathHas: is the folder in the user's PATH?
func userPathHas(dir string) bool {
	raw, _, err := userPathGet()
	if err != nil {
		return false
	}
	return userPathHasEntry(raw, dir)
}

// userPathRemove removes from the USER's PATH ONLY the binary's folder
// entry (never cleans the whole PATH). Idempotent no-op if it is not there.
func userPathRemove(dir string) (removed bool, detail string, err error) {
	raw, expand, err := userPathGet()
	if err != nil {
		return false, "", err
	}
	newRaw, removed := userPathWithoutEntry(raw, dir)
	if !removed {
		return false, fmt.Sprintf("%s was not in the user PATH: no changes (idempotent)", dir), nil
	}
	if err := userPathSet(newRaw, expand); err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf("removed from the user PATH only the entry %s (the rest of the PATH untouched)", dir), nil
}

// ---------------------------------------------------------------- scheduled task

// SUPERVISION constants (Task 6, req 4): the install task carries
// automatic restart — if the daemon dies abruptly (crash, panic,
// kill -9), the Scheduler relaunches it. TWO pieces, with the host's
// empirical finding (measured before implementing):
//
//   - RestartOnFailure (Count/Interval): only covers task STARTUP
//     failures — VERIFIED on the host that a program exit code ≠ 0 does NOT
//     trigger it (Last Result 1 and the Scheduler does NOT relaunch: it is the
//     Scheduler's documented behavior, not a local bug).
//   - The trigger's Repetition (every supervisionRepetitionMin, indefinite) +
//     MultipleInstances IgnoreNew: the piece that DOES relaunch — with the
//     daemon alive each pass does nothing (instance running); with the daemon
//     dead the next pass starts it. VERIFIED on the host: process
//     killed with taskkill /F → new PID of the same exe in ~40 s.
const (
	supervisionRestartCount       = 3
	supervisionRestartIntervalMin = 1
	supervisionRepetitionMin      = 1
)

// psRestartSettingsScript returns the New-ScheduledTaskSettingsSet with the
// basic supervision (PURE string, testable; via fallback when
// XML re-registration is not available): RestartCount/RestartInterval +
// ExecutionTimeLimit PT0S (NO 72h cap — a daemon that runs indefinitely
// must not be killed by the Scheduler: that was dying silently).
func psRestartSettingsScript() string {
	return fmt.Sprintf(
		"New-ScheduledTaskSettingsSet -RestartCount %d -RestartInterval (New-TimeSpan -Minutes %d) -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries",
		supervisionRestartCount, supervisionRestartIntervalMin)
}

// applyRestartSettings applies the basic supervision to the already-created
// task (Set-ScheduledTask; pure argv via -EncodedCommand — never cmd.exe,
// §2.1.2). FALLBACK path: covers RestartOnFailure (startup failures) but NOT
// the repetition pass (the cmdlet does not accept an indefinite
// RepetitionDuration — measured: "value which is incorrectly formatted or out
// of range" with TimeSpan.MaxValue).
func applyRestartSettings(taskName string) error {
	script := "$s = " + psRestartSettingsScript() + "; Set-ScheduledTask -TaskName '" + psQuote(taskName) + "' -Settings $s | Out-Null"
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(script)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, truncate(strings.TrimSpace(string(out)), 200))
	}
	return nil
}

// applySupervisionXML is the MAIN path of supervision (Task 6,
// req 4): reads the task's XML definition (schtasks /Query /XML), PATCHES
// it with patchSupervisionXML (pure, golden-tested) and re-registers it
// with schtasks /Create /XML (argv-list, §2.1.2). Idempotent: if the task
// already carries supervision, nothing changes.
func applySupervisionXML(taskName string) error {
	xml, err := taskDefinitionXML(taskName)
	if err != nil {
		return err
	}
	patched := patchSupervisionXML(xml)
	if patched == xml {
		return nil // already supervised (idempotent reinstall)
	}
	tmp, err := os.CreateTemp("", "scout-task-*.xml")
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

// writeUTF16LEBOM writes s as UTF-16LE with BOM (the format schtasks
// requires in /XML, same as its own /Query /XML output).
func writeUTF16LEBOM(f *os.File, s string) error {
	buf := make([]byte, 0, 2*len(s)+2)
	buf = append(buf, 0xFF, 0xFE) // UTF-16LE BOM
	for _, r := range utf16.Encode([]rune(s)) {
		buf = binary.LittleEndian.AppendUint16(buf, r)
	}
	_, err := f.Write(buf)
	return err
}

// decodeTaskXML decodes schtasks /Query /XML output (UTF-16LE with
// BOM; UTF-8/ASCII fallback if it has no BOM).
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

// patchSupervisionXML (Task 6, req 4 — PURE FUNCTION, golden-tested):
// applies to the XML definition the Scheduler exports:
//
//   - <ExecutionTimeLimit>PT0S</ExecutionTimeLimit> — no 72 h cap that
//     would kill the daemon while running (dying silently by the Scheduler).
//   - <MultipleInstancesPolicy>IgnoreNew — double starts stay in the
//     lock (C2) and the pass does not create second instances. FORCED
//     (Task 6 revision): a pre-existing XML with the OPPOSITE policy
//     (Parallel) is replaced, pair to the ExecutionTimeLimit replacement —
//     the patch stops being fragile against an XML that already carried it.
//   - <DisallowStartIfOnBatteries>false + <StopIfGoingOnBatteries>false —
//     a laptop on battery does not leave the daemon unstarted.
//   - <StartWhenAvailable>true — a missed pass runs as soon as it
//     can (the session reconnects).
//   - <RestartOnFailure><Interval>PT1M</Interval><Count>3</Count> — task
//     STARTUP failures (the program's exit code does NOT trigger it:
//     measured; see constants).
//   - <Repetition><Interval>PT1M</Interval><StopAtDurationEnd>false in the
//     FIRST trigger — the pass that relaunches the dead daemon (the
//     verified piece; the logon trigger repeats every minute INDEFINITELY).
//
// Idempotent: over an already-patched XML nothing changes (returns equal).
func patchSupervisionXML(xml string) string {
	patched := reExecutionTimeLimit.ReplaceAllString(xml,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`)
	patched = reDisallowBatteries.ReplaceAllString(patched,
		`<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>`)
	patched = reStopBatteries.ReplaceAllString(patched,
		`<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>`)
	// Task 6 revision: UNCONDITIONAL replacement (pair of the
	// ExecutionTimeLimit) — a pre-existing XML with Parallel (the opposite
	// policy: second instances, breaks C2) is forced to IgnoreNew. Over an
	// already-applied IgnoreNew the replacement is idempotent.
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
	// The pass (repetition) goes into the XML's FIRST trigger.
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

// Patch regexes (the elements have a fixed shape in the exported XML).
var (
	reExecutionTimeLimit = regexp.MustCompile(`<ExecutionTimeLimit>[^<]*</ExecutionTimeLimit>`)
	reDisallowBatteries  = regexp.MustCompile(`<DisallowStartIfOnBatteries>[^<]*</DisallowStartIfOnBatteries>`)
	reStopBatteries      = regexp.MustCompile(`<StopIfGoingOnBatteries>[^<]*</StopIfGoingOnBatteries>`)
	reStartWhenAvailable = regexp.MustCompile(`<StartWhenAvailable>[^<]*</StartWhenAvailable>`)
	// Task 6 revision: Parallel → IgnoreNew (the previous policy is
	// replaced, not respected: Parallel breaks C2).
	reMultipleInstances = regexp.MustCompile(`<MultipleInstancesPolicy>[^<]*</MultipleInstancesPolicy>`)
)

// parseRepetitionIntervalXML extracts the trigger Repetition's Interval
// ("" if there is no pass). IdleSettings' <RestartOnIdle> is another tag.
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

// autostartInstall creates (or recreates, idempotent) the USER's
// scheduled task: schtasks as an argv-list subprocess (§2.1.2: never a shell
// string), ONLOGON + RL LIMITED, no /RU SYSTEM — never elevation (§1.4).
// Task 6 (req 4): after creating it, RESTART-ON-FAILURE is applied
// (applyRestartSettings): if the daemon dies, the task relaunches it in a
// minute (up to supervisionRestartCount attempts per failed start).
//
// Honest fallback: `schtasks /SC ONLOGON` requires elevation on hosts where a
// standard user's logon trigger is denied (measured: "Access is denied"
// for a limited user). The fallback does NOT elevate and does NOT change
// mechanism: Register-ScheduledTask with an AtLogOn trigger of the user
// THEMSELVES (same user scheduled task, limited principal by default) and the
// SAME supervision configuration (RestartCount/RestartInterval). If that
// also fails → FAIL with the manual alternative.
func autostartInstall(b *checkBuilder, exe, taskName string) {
	existed := taskExists(taskName)
	args := schtasksCreateArgs(taskName, exe)
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err == nil {
		// Task 6 (req 4): supervision over the just-created task — the
		// XML path (repetition + RestartOnFailure + PT0S). A failure here does
		// NOT sink the installation: the task exists; the worst case is an
		// honest WARN (missing a piece), never a silent FAIL.
		state, detail := supervisionApplied(taskName)
		b.add("install", "supervision (restart)", state, detail)
		if existed {
			b.add("install", "scheduled task", CheckWARN, fmt.Sprintf("task %q already existed: recreated/updated with /F (idempotent) — ONLOGON, RL LIMITED, NO /RU SYSTEM (§1.4: no elevation)", taskName))
			return
		}
		b.add("install", "scheduled task", CheckOK, fmt.Sprintf("USER task %q created via schtasks: ONLOGON, RL LIMITED, no /RU SYSTEM (§1.4)", taskName))
		return
	}
	// No-elevation fallback (same mechanism, logon trigger of the user
	// themselves). The script goes via -EncodedCommand (no cmd.exe nor quoting).
	script := "$a = New-ScheduledTaskAction -Execute '" + psQuote(exe) + "' -Argument 'watch'; " +
		"$t = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME; " +
		"$s = " + psRestartSettingsScript() + "; " +
		"Register-ScheduledTask -TaskName '" + psQuote(taskName) + "' -Action $a -Trigger $t -Settings $s -Force | Out-Null"
	out2, err2 := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(script)).CombinedOutput()
	if err2 != nil {
		b.add("install", "scheduled task", CheckFAIL, fmt.Sprintf(
			"schtasks /Create: %v: %s; fallback Register-ScheduledTask: %v: %s — create the task by hand (GUI: \"only when YOUR user is logged on\", action \"%s\" watch; or Register-ScheduledTask with trigger -AtLogOn -User $env:USERNAME); §1.4: NEVER /RU SYSTEM nor elevation",
			err, truncate(strings.TrimSpace(string(out)), 160), err2, truncate(strings.TrimSpace(string(out2)), 160), exe))
		return
	}
	// Task 6 (req 4): the same supervision over the fallback's task.
	state, detail := supervisionApplied(taskName)
	b.add("install", "supervision (restart)", state, detail)
	if existed {
		b.add("install", "scheduled task", CheckWARN, fmt.Sprintf("task %q already existed: recreated/updated (idempotent) via Register-ScheduledTask (schtasks /SC ONLOGON was denied without elevation) — AtLogOn trigger of YOUR user, limited principal, no /RU SYSTEM (§1.4)", taskName))
		return
	}
	b.add("install", "scheduled task", CheckOK, fmt.Sprintf("USER task %q created via Register-ScheduledTask (schtasks /SC ONLOGON was denied without elevation on this host): AtLogOn trigger of YOUR user, limited principal, no /RU SYSTEM (§1.4)", taskName))
}

// supervisionApplied applies supervision (main XML path; if it is not
// available, the Set-ScheduledTask fallback) and returns the HONEST state
// for install's step — the task is ALWAYS created: the worst case is
// WARN (missing a piece), never a silent FAIL.
func supervisionApplied(taskName string) (CheckState, string) {
	if err := applySupervisionXML(taskName); err == nil {
		return CheckOK, fmt.Sprintf("automatic restart applied via XML: if the daemon dies, the task relaunches it (pass every %d min + RestartOnFailure %d×%d min on startup failure; no 72 h cap)",
			supervisionRepetitionMin, supervisionRestartCount, supervisionRestartIntervalMin)
	}
	if err := applyRestartSettings(taskName); err == nil {
		return CheckWARN, fmt.Sprintf("automatic restart applied via Set-ScheduledTask (RestartOnFailure %d×%d min + no 72 h cap) — WITHOUT the repetition pass (XML re-registration was not available): if the daemon dies abruptly, reinstall to apply it fully", supervisionRestartCount, supervisionRestartIntervalMin)
	}
	return CheckWARN, "the task was created but WITHOUT automatic restart (neither via XML nor via Set-ScheduledTask): reinstall to apply it — until then, if the daemon dies it does NOT relaunch itself"
}

// psQuote escapes for a PowerShell single-quoted literal (' → ”).
func psQuote(s string) string { return strings.ReplaceAll(s, "'", "''") }

// psEncoded encodes a script as -EncodedCommand (base64 UTF-16LE):
// argv-list, no cmd.exe and no quoting problems.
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
		b.add("uninstall", "scheduled task", CheckINFO, fmt.Sprintf("no task %q (idempotent)", taskName))
		return
	}
	args := schtasksDeleteArgs(taskName)
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		b.add("uninstall", "scheduled task", CheckFAIL, fmt.Sprintf("schtasks /Delete: %v: %s", err, truncate(strings.TrimSpace(string(out)), 240)))
		return
	}
	b.add("uninstall", "scheduled task", CheckOK, fmt.Sprintf("task %q deleted (schtasks /Delete /F)", taskName))
}

// ---------------------------------------------------------------- daemon stop

// stopDaemonPID: ELEGANT attempt (taskkill without /F sends WM_CLOSE; a
// detached console process may ignore it — the caller checks the lock and
// only then forces).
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

// startWatchDetached launches `<exe> watch` detached (no new console nor
// installer group) and does not wait: the daemon stays in the background.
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

// ---------------------------------------------------------------- elevation (§1.4)

func processIsElevated() (bool, error) {
	t, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return false, err
	}
	defer t.Close()
	return t.IsElevated(), nil
}
