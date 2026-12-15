// `mirlum service status` (Encargo 6, req 4 — el ÚNICO comando nuevo):
// consulta si hay SUPERVISIÓN instalada (la que `mirlum install` ya
// configura en la tarea programada / unidad systemd --user / LaunchAgent del
// usuario) y si el daemon está vivo (sondeo del lock C2, el mismo que
// status/doctor — SaludDaemon). NO instala ni desinstala nada: esos comandos
// YA existen (install/uninstall) y NO se duplican. Salida tabla + --json.
//
// Exit codes (§7): 0 informativo en todo caso — el estado de la supervisión
// es un diagnóstico, no un fallo del comando; los checks llevan su propio
// OK/WARN/FAIL como doctor.
package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/spf13/cobra"
)

func newServiceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Estado de la supervisión del daemon (la instala `mirlum install`)",
	}
	cmd.AddCommand(newServiceStatusCmd())
	return cmd
}

func newServiceStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Consulta si hay supervisión (reinicio automático) y si el daemon está vivo",
		Long: `Consulta la supervisión del daemon (Encargo 6: el daemon no muere en silencio):

  - ¿Hay supervisión instalada? Windows: la tarea programada del USUARIO con
    reinicio automático (RestartOnFailure); Linux: la unidad systemd --user
    con Restart=on-failure; macOS: el LaunchAgent con KeepAlive.
  - ¿Está vivo el daemon? Sondeo del lock (C2), el MISMO que status/doctor.
  - Si el daemon está caído: desde hace cuánto (estimado por la ÚLTIMA
    ESCRITURA del buffer — el daemon es el único escritor, D5).

La supervisión la INSTALA ` + "`mirlum install`" + ` y la QUITA
` + "`mirlum uninstall`" + ` — este comando no duplica nada: solo consulta.`,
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

// ServiceStatusView es la salida de `service status` (tabla y --json salen de
// aquí).
type ServiceStatusView struct {
	GeneratedAtMS int64           `json:"generated_at_ms"`
	Supervision   SupervisionInfo `json:"supervision"`
	Daemon        DaemonStatus    `json:"daemon"`
	DownSinceMS   int64           `json:"down_since_ms,omitempty"` // última escritura del buffer (est. de la caída)
	NowMS         int64           `json:"now_ms"`
	// ContractVersion (paso 2, RF-0.11/RNF-08): versión del contrato de
	// salida --json. SIEMPRE presente (sin omitempty), independiente del
	// schema_version del buffer. Al FINAL para no alterar el orden de las
	// claves existentes.
	ContractVersion string `json:"contract_version"`
}

// runServiceStatus sondea supervisión + daemon (lectura pura; nunca toca el
// lock ni al Programador/systemd/launchctl en escritura). El error del
// sondeo del lock se PROPAGA (revisión del Encargo 6): un lock ilegible se
// reporta como "sondeo del lock no disponible" (daemonStatusDe, la MISMA
// honestidad que doctor/status) — no como "daemon caído".
func runServiceStatus(ps paths.PathSet, cfg config.Config) ServiceStatusView {
	now := time.Now()
	sal, perr := sondearSaludDaemon(ps, cfg, now, 0, sondearSupervision())
	return ServiceStatusView{
		ContractVersion: ContractVersion,
		GeneratedAtMS:   now.UnixMilli(),
		Supervision:     *sal.Supervision,
		Daemon:          daemonStatusDe(sal, perr),
		DownSinceMS:     sal.DownSinceMS,
		NowMS:           now.UnixMilli(),
	}
}

// renderServiceStatus imprime la vista (tabla con estados doctor, o JSON).
func renderServiceStatus(w *os.File, v ServiceStatusView, asJSON bool) {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
		return
	}
	fmt.Fprintln(w, "\n== service status ==")
	fmt.Fprintf(w, "[%s] supervisión: %s\n", colorServiceState(serviceSupervisionState(&v.Supervision)), v.Supervision.Header())
	fmt.Fprintf(w, "[%s] daemon: %s\n", colorServiceState(serviceDaemonState(v)), textoDaemonConCaída(v))
	if v.Daemon.Running {
		fmt.Fprintln(w, "→ Si el daemon muere, la supervisión lo relanza solo (Encargo 6). Revisa con `mirlum status`.")
	} else if v.Supervision.Installed && v.Supervision.Restart {
		fmt.Fprintln(w, "→ La supervisión lo relanzará en el próximo intento (RestartCount/RestartSec del mecanismo del OS).")
	} else {
		fmt.Fprintln(w, "→ Sin supervisión el daemon NO se relanza solo: corre `mirlum install`.")
	}
}

func colorServiceState(s CheckState) string { return colorDoctorState(s) }

// serviceSupervisionState traduce la supervisión al estado del check.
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

// serviceDaemonState: OK vivo / WARN muerto — el sondeo NO disponible es
// WARN también (el motivo va en la línea: "sondeo del lock no disponible",
// daemonStatusDe) — coherente con doctor, que usa WARN para el sondeo
// erróneo (coherencia de honestidad, revisión del Encargo 6).
func serviceDaemonState(v ServiceStatusView) CheckState {
	if v.Daemon.Running {
		return CheckOK
	}
	return CheckWARN
}

// textoDaemonConCaída es la línea de daemon con la estimación de caída
// (Encargo 6, req 5) reutilizada por status/doctor vía SaludDaemon.
func textoDaemonConCaída(v ServiceStatusView) string {
	txt := v.Daemon.Reason
	if !v.Daemon.Running && v.DownSinceMS > 0 {
		txt += fmt.Sprintf(" — lleva caída desde %s (est.: última escritura del buffer)", humanAgo(v.DownSinceMS, v.NowMS))
	}
	return txt
}
