// `scout service status` (Task 6, req 4 — the ONLY new command):
// queries whether there is SUPERVISION installed (the one `scout install`
// already configures in the user's scheduled task / systemd --user unit /
// LaunchAgent) and whether the daemon is alive (lock probe C2, the same as
// status/doctor — DaemonHealth). It neither installs nor uninstalls anything:
// those commands ALREADY exist (install/uninstall) and are NOT duplicated.
// Output table + --json.
//
// Exit codes (§7): 0 informational in every case — the supervision state is
// a diagnosis, not a command failure; the checks carry their own
// OK/WARN/FAIL like doctor.
package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/spf13/cobra"
)

func newServiceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Daemon supervision state (`scout install` sets it up)",
	}
	cmd.AddCommand(newServiceStatusCmd())
	return cmd
}

func newServiceStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Query whether there is supervision (automatic restart) and whether the daemon is alive",
		Long: `Query the daemon's supervision (Task 6: the daemon does not die silently):

  - Is supervision installed? Windows: the USER's scheduled task with
    automatic restart (RestartOnFailure); Linux: the systemd --user unit
    with Restart=on-failure; macOS: the LaunchAgent with KeepAlive.
  - Is the daemon alive? Lock probe (C2), the SAME one status/doctor use.
  - If the daemon is down: for how long (estimated from the LAST
    BUFFER WRITE — the daemon is the only writer, D5).

The supervision is INSTALLED by ` + "`scout install`" + ` and REMOVED by
` + "`scout uninstall`" + ` — this command duplicates nothing: it only queries.`,
		RunE: func(c *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			setupColorMode(c, cfg, os.Stdout)
			asJSON, _ := c.Flags().GetBool("json")
			renderServiceStatus(os.Stdout, runServiceStatus(ps, cfg), asJSON)
			return nil
		},
	}
	return cmd
}

// ServiceStatusView is `service status`'s output (table and --json both come
// from here).
type ServiceStatusView struct {
	GeneratedAtMS int64           `json:"generated_at_ms"`
	Supervision   SupervisionInfo `json:"supervision"`
	Daemon        DaemonStatus    `json:"daemon"`
	DownSinceMS   int64           `json:"down_since_ms,omitempty"` // last buffer write (downtime estimate)
	NowMS         int64           `json:"now_ms"`
	// ContractVersion (step 2, RF-0.11/RNF-08): the --json output
	// contract's version. ALWAYS present (no omitempty), independent of the
	// buffer's schema_version. At the END so the order of the existing keys
	// is not altered.
	ContractVersion string `json:"contract_version"`
}

// runServiceStatus probes supervision + daemon (pure read; never writes to
// the lock nor to the Scheduler/systemd/launchctl). The lock probe error
// PROPAGATES (Task 6 revision): an unreadable lock is reported as
// "lock probe not available" (daemonStatusFrom, the SAME honesty as
// doctor/status) — not as "daemon down".
func runServiceStatus(ps paths.PathSet, cfg config.Config) ServiceStatusView {
	now := time.Now()
	health, perr := probeDaemonHealth(ps, cfg, now, 0, probeSupervision())
	return ServiceStatusView{
		ContractVersion: ContractVersion,
		GeneratedAtMS:   now.UnixMilli(),
		Supervision:     *health.Supervision,
		Daemon:          daemonStatusFrom(health, perr),
		DownSinceMS:     health.DownSinceMS,
		NowMS:           now.UnixMilli(),
	}
}

// renderServiceStatus prints the view (table with doctor states, or JSON).
func renderServiceStatus(w *os.File, v ServiceStatusView, asJSON bool) {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
		return
	}
	fmt.Fprintln(w, "\n== service status ==")
	fmt.Fprintf(w, "[%s] supervision: %s\n", colorServiceState(serviceSupervisionState(&v.Supervision)), v.Supervision.Header())
	fmt.Fprintf(w, "[%s] daemon: %s\n", colorServiceState(serviceDaemonState(v)), daemonTextWithDowntime(v))
	if v.Daemon.Running {
		fmt.Fprintln(w, "→ If the daemon dies, supervision relaunches it (Task 6). Check with `scout status`.")
	} else if v.Supervision.Installed && v.Supervision.Restart {
		fmt.Fprintln(w, "→ Supervision will relaunch it on the next attempt (RestartCount/RestartSec of the OS mechanism).")
	} else {
		fmt.Fprintln(w, "→ Without supervision the daemon does NOT relaunch itself: run `scout install`.")
	}
}

func colorServiceState(s CheckState) string { return colorDoctorState(s) }

// serviceSupervisionState translates the supervision into the check state.
func serviceSupervisionState(s *SupervisionInfo) CheckState {
	switch {
	case s.Err != "":
		return CheckWARN
	case s.Installed && s.Restart:
		return CheckOK
	case s.Installed:
		return CheckWARN
	default:
		return CheckINFO
	}
}

// serviceDaemonState: OK alive / WARN dead — an UNAVAILABLE probe is
// WARN too (the reason goes on the line: "lock probe not available",
// daemonStatusFrom) — coherent with doctor, which uses WARN for a failed
// probe (honesty coherence, Task 6 revision).
func serviceDaemonState(v ServiceStatusView) CheckState {
	if v.Daemon.Running {
		return CheckOK
	}
	return CheckWARN
}

// daemonTextWithDowntime is the daemon line with the downtime estimate
// (Task 6, req 5) reused by status/doctor via DaemonHealth.
func daemonTextWithDowntime(v ServiceStatusView) string {
	txt := v.Daemon.Reason
	if !v.Daemon.Running && v.DownSinceMS > 0 {
		txt += fmt.Sprintf(" — down for %s (est.: last buffer write)", humanAgo(v.DownSinceMS, v.NowMS))
	}
	return txt
}
