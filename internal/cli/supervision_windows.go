//go:build windows

// Supervision on Windows (Task 6, req 4): the USER's scheduled task
// that `install` already creates (same name, default "scout") — `service status`
// queries whether it exists and whether it carries RestartOnFailure (RestartCount +
// RestartInterval). The read is of the task DEFINITION (schtasks
// XML), without touching the daemon or the Scheduler.
package cli

import (
	"fmt"
	"os/exec"
	"strings"
)

func supervisionProbe(taskName string) SupervisionInfo {
	if !taskExists(taskName) {
		return SupervisionInfo{Probed: true, Detail: fmt.Sprintf("no scheduled task %q: no autostart nor restart (run `scout install`)", taskName)}
	}
	xml, err := taskDefinitionXML(taskName)
	if err != nil {
		return SupervisionInfo{Installed: true, Detail: fmt.Sprintf("task %q present (the definition could not be read: %v)", taskName, err)}
	}
	count, interval, _ := parseRestartOnFailureXML(xml)
	rep := parseRepetitionIntervalXML(xml)
	switch {
	case rep == "" && count == "":
		return SupervisionInfo{Installed: true, Detail: fmt.Sprintf("task %q WITHOUT automatic restart: reinstall with `scout install` so the daemon relaunches itself", taskName)}
	case rep != "":
		detail := fmt.Sprintf("task %q with automatic restart: repetition every %s that relaunches the dead daemon", taskName, rep)
		if count != "" {
			detail += fmt.Sprintf(" (+ RestartOnFailure %s retry(ies) every %s for startup failures)", count, interval)
		}
		return SupervisionInfo{Probed: true, Installed: true, Restart: true, Detail: detail}
	default:
		return SupervisionInfo{Probed: true, Installed: true, Restart: true,
			Detail: fmt.Sprintf("task %q with half automatic restart: RestartOnFailure %s×%s (only covers startup failures — reinstall with `scout install` for the repetition pass)", taskName, count, interval)}
	}
}

// taskDefinitionXML requests the task definition as XML and decodes it
// (argv-list; never shell interpolation, §2.1.2).
func taskDefinitionXML(taskName string) (string, error) {
	out, err := exec.Command("schtasks", "/Query", "/TN", taskName, "/XML").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, truncate(strings.TrimSpace(string(out)), 160))
	}
	return decodeTaskXML(out), nil
}

// parseRestartOnFailureXML extracts RestartCount/RestartInterval from the task's
// XML (PURE function, testable): <RestartOnFailure><Interval>PT1M</Interval>
// <Count>3</Count></RestartOnFailure>.
func parseRestartOnFailureXML(xml string) (count, interval string, ok bool) {
	const tag = "<RestartOnFailure>"
	i := strings.Index(xml, tag)
	if i < 0 {
		return "", "", false
	}
	block := xml[i+len(tag):]
	if j := strings.Index(block, "</RestartOnFailure>"); j >= 0 {
		block = block[:j]
	}
	count = xmlFirstValue(block, "<Count>")
	interval = xmlFirstValue(block, "<Interval>")
	if count == "" || count == "0" {
		return "", "", false
	}
	return count, interval, true
}

// xmlFirstValue returns the text inside <tag>…</tag> ("" if missing).
func xmlFirstValue(block, tag string) string {
	i := strings.Index(block, tag)
	if i < 0 {
		return ""
	}
	rest := block[i+len(tag):]
	j := strings.Index(rest, "</"+strings.Trim(tag, "<>")+">")
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:j])
}
