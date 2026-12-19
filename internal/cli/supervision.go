// Daemon supervision (Task 6, req 4): `install` SETS IT UP (the existing
// scheduled task / systemd --user unit / LaunchAgent gain restart-on-failure
// — NOTHING is duplicated: there are no `service install`/
// `service uninstall` commands), and `service status` QUERIES it along with the
// daemon state. doctor also reports it (new check). The state depends on each
// OS's mechanism:
//
//   - Windows: the scheduled task exists AND carries RestartOnFailure
//     (RestartCount + RestartInterval — if the daemon dies, the Scheduler
//     relaunches it).
//   - Linux: the systemd --user unit exists AND declares Restart=on-failure.
//   - macOS: the LaunchAgent exists AND declares KeepAlive (restart-on-failure
//     semantics: SuccessfulExit=false — it relaunches only if the
//     daemon exited with ≠ 0).
//
// The real EXECUTION of systemctl/launchctl remains [TO BE VERIFIED by CI] (as
// with install); Windows is verified on the host (restart cycle test).
package cli

// SupervisionInfo is the probed state of the supervision (install creates it;
// service status/doctor query it).
type SupervisionInfo struct {
	Probed    bool   `json:"sondeada"` // the OS mechanism could be probed
	Installed bool   `json:"installed"`
	Restart   bool   `json:"restart_on_failure"`
	Detail    string `json:"detail"`
	Err       string `json:"error,omitempty"` // the probe was NOT conclusive
}

// scoutTaskName is the default task name on Windows (the same one
// install/uninstall use by default; the hidden --task-name flag only
// exists for tests). On POSIX the unit/plist have a fixed path.
const scoutTaskName = "scout"

// Header is the status header text (Task 6, req 5): it says whether
// supervision is installed and whether the daemon relaunches itself.
func (s *SupervisionInfo) Header() string {
	switch {
	case s == nil:
		return "" // not probed: the header says nothing (honest)
	case s.Err != "":
		return "unknown (" + s.Err + ")"
	case s.Installed && s.Restart:
		return "installed (automatic restart)"
	case s.Installed:
		return "installed WITHOUT automatic restart — reinstall with `scout install`"
	default:
		return "not installed (run `scout install`)"
	}
}

// probeSupervision queries the OS mechanism (task/unit/plist) and whether it
// declares automatic restart. It never modifies anything: read-only. The
// default name is the same one install/uninstall use (scoutTaskName on
// Windows; fixed unit/plist path on POSIX); the tests inject the
// test task's name.
func probeSupervision() *SupervisionInfo {
	s := supervisionProbe(scoutTaskName)
	return &s
}

// supervisionProbe is implemented per OS (supervision_windows.go,
// supervision_posix.go): taskName selects the task to probe (POSIX
// ignores it: the unit/plist have a fixed path).
