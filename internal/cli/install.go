// `agentwatch install` (Opción A: el binario ES el instalador). Instala
// agentwatch POR USUARIO (§1.4 — regla de diseño, no opción): binario en
// ejecución → carpeta del usuario, PATH del usuario, y arranque automático
// del usuario (tarea programada / unidad systemd --user / LaunchAgent).
// Idempotente: correrlo de nuevo actualiza el binario si es más nuevo y no
// duplica nada. La mecánica compartida y lo por-OS viven en lifecycle.go,
// install_templates.go y los archivos install_* por plataforma.
package cli

import (
	"fmt"
	"os"

	"agentwatch/internal/config"
	"github.com/spf13/cobra"
)

// InstallOptions parametriza `agentwatch install`.
type InstallOptions struct {
	NoTask   bool   // solo binario+PATH (sin arranque automático)
	RunNow   bool   // lanza el primer `watch` en background tras instalar
	TaskName string // nombre de la tarea programada (Windows; oculto: tests usan un nombre distinto)
	JSON     bool
}

func newInstallCmd() *cobra.Command {
	var opts InstallOptions
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Instala agentwatch por USUARIO: binario + PATH + arranque automático (sin elevación, §1.4)",
		Long: `Instala agentwatch por usuario (§1.4: servicio del usuario, NUNCA del sistema — jamás pide elevación):

  1. Copia el binario en ejecución a la carpeta del usuario
     (Windows: %LOCALAPPDATA%\agentwatch-bin · Linux/macOS: ~/.local/bin).
  2. Añade esa carpeta al PATH del usuario (no duplica si ya está).
  3. Crea el arranque automático del usuario CON SUPERVISIÓN (Encargo 6:
     si el daemon muere de forma abrupta, se relanza solo):
     - Windows: tarea programada ONLOGON /RL LIMITED (sin /RU SYSTEM)
       con reinicio automático (3 reintentos cada 1 min al fallar)
     - Linux:   unidad systemd --user (~/.config/systemd/user/agentwatch.service)
       con Restart=on-failure + RestartSec
     - macOS:   LaunchAgent (~/Library/LaunchAgents/com.agentwatch.plist)
       con KeepAlive (reinicio al fallar, SuccessfulExit=false)
  4. Imprime un resumen y sugiere ` + "`agentwatch doctor`" + ` (y
     ` + "`agentwatch service status`" + ` consulta la supervisión).

Idempotente: correrlo de nuevo actualiza el binario si es más nuevo.`,
		RunE: func(c *cobra.Command, args []string) error {
			opts.JSON, _ = c.Flags().GetBool("json")
			// install no carga config (D8): modo auto con el flag --color del
			// root (mecanismo ÚNICO de color, color.go — renderSteps consulta
			// colorEnabled()).
			setupColorMode(c, config.Config{}, os.Stdout)
			steps, err := runInstall(opts)
			renderSteps(os.Stdout, "install", steps, opts.JSON, err != nil)
			return err
		},
	}
	cmd.Flags().BoolVar(&opts.NoTask, "no-task", false, "instala solo binario+PATH, sin arranque automático")
	cmd.Flags().BoolVar(&opts.RunNow, "run-now", false, "lanza el primer 'watch' en background tras instalar")
	cmd.Flags().StringVar(&opts.TaskName, "task-name", "agentwatch", "nombre de la tarea programada (oculto; para tests)")
	_ = cmd.Flags().MarkHidden("task-name")
	return cmd
}

// runInstall ejecuta la instalación (los pasos quedan como Checks para el
// render). Los errores duros (exit 1) se devuelven; el reporte ya se imprimió.
func runInstall(opts InstallOptions) ([]Check, error) {
	b := &checkBuilder{}
	g := "install"

	self, err := selfExePath()
	if err != nil {
		return nil, fmt.Errorf("install: localizando el binario en ejecución: %w", err)
	}
	dir, dest, err := installDest()
	if err != nil {
		return nil, err
	}

	// Regla transversal §1.4: jamás elevación (aviso honesto si el proceso
	// corre elevado/root: la instalación es del USUARIO).
	warnElevation(b)

	// Residuo de un uninstall anterior corrido desde el propio binario
	// (Windows lo aparta como <dest>.old): ya no está bloqueado, se borra.
	if cleaned := cleanStaleBinary(dest); cleaned != "" {
		b.add(g, "binario (residuo)", CheckOK, cleaned)
	}

	// 1) binario (idempotente: reemplaza si el origen es más nuevo).
	detail, err := copyBinaryTo(self, dest)
	if err != nil {
		b.add(g, "binario", CheckFAIL, err.Error())
		return nil, err
	}
	b.add(g, "binario", CheckOK, detail)

	// 2) PATH del usuario.
	changed, detail, err := userPathInstall(dir)
	if err != nil {
		b.add(g, "PATH de usuario", CheckFAIL, err.Error())
		return nil, err
	}
	b.add(g, "PATH de usuario", CheckOK, detail)
	_ = changed // el detalle del paso ya informa si cambió (nota de reabrir terminal va en el render)

	// 3) arranque automático del usuario (§1.4).
	switch {
	case opts.NoTask:
		b.add(g, "arranque automático", CheckINFO, "omitido por --no-task (solo binario+PATH)")
	default:
		autostartInstall(b, dest, opts.TaskName)
	}

	// 4) --run-now: primer watch en background.
	if opts.RunNow {
		if err := startWatchDetached(dest); err != nil {
			b.add(g, "run-now", CheckWARN, fmt.Sprintf("no se pudo lanzar el primer watch: %v — corre `agentwatch watch` a mano", err))
		} else {
			b.add(g, "run-now", CheckOK, fmt.Sprintf("primer `watch` lanzado en background (%s watch); la primera muestra tardará unos segundos — corre `agentwatch status`", dest))
		}
	}
	return b.checks, nil
}
