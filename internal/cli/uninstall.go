// `agentwatch uninstall` (Opción A: el binario ES el instalador — y también
// su desinstalador). Revierte exactamente lo que `install` hizo, en orden:
// daemon (ProbeLock C2 SIN tomar el lock; validación del poseedor — jamás
// matar un PID arbitrario) → autostart del usuario → PATH del usuario (SOLO
// la carpeta del binario) → binario copiado → datos. Idempotente (sin
// instalación previa → mensaje claro, exit 0) y por defecto CONSERVA
// datadir+config (y hash.key, R8); con --purge-data los borra tras imprimir
// la advertencia R8 y exigir confirmación.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentwatch/internal/config"
	"agentwatch/internal/daemon"
	"agentwatch/internal/paths"
	"github.com/spf13/cobra"
)

// UninstallOptions parametriza `agentwatch uninstall`.
type UninstallOptions struct {
	PurgeData bool   // borrar datadir+config (hash.key incluido) — exige confirmación o --yes
	Yes       bool   // confirmación para scripts (no interactiva)
	TaskName  string // nombre de la tarea programada (Windows; oculto: tests)
	JSON      bool
}

func newUninstallCmd() *cobra.Command {
	var opts UninstallOptions
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Desinstala agentwatch: detiene el daemon, quita autostart/PATH/binario; datos conservados salvo --purge-data",
		Long: `Desinstala agentwatch en orden (idempotente: sin instalación previa → mensaje claro, exit 0):

  1. Detiene el daemon si corre (ProbeLock C2 SIN tomar el lock; valida que el
     poseedor es un proceso de agentwatch antes de señalizar — jamás mata un
     PID arbitrario).
  2. Quita el arranque automático del usuario (tarea / unidad systemd / LaunchAgent).
  3. Quita del PATH del usuario SOLO la carpeta del binario.
  4. Borra el binario copiado (carpeta agentwatch-bin / ~/.local/bin/agentwatch).
     Si el uninstall corre DESDE ese mismo binario en Windows, lo aparta a
     <binario>.old (Windows no permite borrar la imagen en ejecución); el
     residuo queda desbloqueado al terminar el proceso y lo borra el siguiente
     install/uninstall.
  5. Datos: por defecto CONSERVA datadir+config (y hash.key) e imprime la ruta.
     Con --purge-data los borra: imprime ANTES la advertencia R8 (borrar
     hash.key rompe la correlación de project_hash de forma irreversible) y
     exige confirmación interactiva ('y') o --yes para scripts.`,
		RunE: func(c *cobra.Command, args []string) error {
			opts.JSON, _ = c.Flags().GetBool("json")
			// uninstall no carga config (D8): modo auto con el flag --color
			// del root (mecanismo ÚNICO de color, color.go).
			setupColorMode(c, config.Config{}, os.Stdout)
			steps, err := runUninstall(opts, c.InOrStdin(), os.Stdout)
			renderSteps(os.Stdout, "uninstall", steps, opts.JSON, err != nil)
			return err
		},
	}
	cmd.Flags().BoolVar(&opts.PurgeData, "purge-data", false, "borra también datadir+config (hash.key incluido — advertencia R8; exige confirmación o --yes)")
	cmd.Flags().BoolVar(&opts.Yes, "yes", false, "confirma --purge-data sin prompt (para scripts)")
	cmd.Flags().StringVar(&opts.TaskName, "task-name", "agentwatch", "nombre de la tarea programada (oculto; para tests)")
	_ = cmd.Flags().MarkHidden("task-name")
	return cmd
}

// runUninstall revierte la instalación (exit 3 si algo crítico quedó sin
// resolver, §7; los pasos son idempotentes).
func runUninstall(opts UninstallOptions, in io.Reader, out io.Writer) ([]Check, error) {
	b := &checkBuilder{}
	g := "uninstall"

	ps, err := paths.Default()
	if err != nil {
		return nil, fmt.Errorf("uninstall: resolviendo rutas del usuario: %w", err)
	}
	dir, dest, err := installDest()
	if err != nil {
		return nil, err
	}

	// Residuo de un autoborrado anterior (Windows: el uninstall corrido desde
	// el propio binario lo aparta como <dest>.old): el proceso que lo
	// bloqueaba ya terminó, así que aquí sí se puede borrar.
	if cleaned := cleanStaleBinary(dest); cleaned != "" {
		b.add(g, "binario (residuo)", CheckOK, cleaned)
	}

	// Idempotente: sin instalación previa → mensaje claro, exit 0 (no error).
	if nothingInstalled(ps, dest, dir, opts.TaskName) {
		b.add(g, "instalación", CheckINFO, "no hay instalación de agentwatch para este usuario: nada que desinstalar (exit 0)")
		b.add(g, "datos", CheckINFO, fmt.Sprintf("datadir %s y config %s sin borrar (usa --purge-data si quieres limpiarlos)", ps.Datadir, ps.ConfigDir))
		return b.checks, nil
	}

	// 1) daemon vivo → shutdown elegante (con validación del poseedor).
	stopDaemonStep(b, ps, dest)

	// 2) arranque automático del usuario.
	autostartRemove(b, opts.TaskName)

	// 3) PATH del usuario: SOLO la carpeta del binario.
	removed, detail, err := userPathRemove(dir)
	if err != nil {
		// checkBuilder.add YA incrementa b.fails en CheckFAIL (doctor.go):
		// no duplicar el conteo (el exit 3 no cambia).
		b.add(g, "PATH de usuario", CheckFAIL, err.Error())
	} else if removed {
		b.add(g, "PATH de usuario", CheckOK, detail)
	} else {
		b.add(g, "PATH de usuario", CheckINFO, detail)
	}

	// 4) binario copiado.
	removeBinaryStep(b, dest)

	// 5) datos (default: conservar; --purge-data: R8 + confirmación).
	if err := dataStep(b, opts, in, out, ps); err != nil {
		return b.checks, err
	}

	// §7: exit 3 solo si algo crítico quedó sin resolver.
	if b.fails > 0 {
		return b.checks, ErrExit3
	}
	return b.checks, nil
}

// nothingInstalled informa si NO hay nada de agentwatch instalado para este
// usuario (lock, autostart, PATH, binario, datos) — uninstall idempotente.
func nothingInstalled(ps paths.PathSet, dest, dir, taskName string) bool {
	if fileExists(dest) || dirExists(ps.Datadir) || dirExists(ps.ConfigDir) {
		return false
	}
	if probe, err := daemon.ProbeLock(ps.DaemonLock); err != nil || probe.Exists {
		return false
	}
	if autostartPresent(taskName) {
		return false
	}
	if userPathHas(dir) {
		return false
	}
	return true
}

// ---------------------------------------------------------------- daemon stop

// stopDaemonStep detiene el daemon si corre: ProbeLock SIN tomar el lock (C2),
// validación del poseedor (JAMÁS matar un PID arbitrario) y shutdown elegante
// con verificación de que el lock se liberó.
func stopDaemonStep(b *checkBuilder, ps paths.PathSet, dest string) {
	g := "uninstall"
	probe, err := daemon.ProbeLock(ps.DaemonLock)
	if err != nil {
		b.add(g, "daemon (C2)", CheckWARN, "sondeo del lock no disponible: "+err.Error()+" — verifica a mano con `agentwatch status`")
		return
	}
	if !probe.Running() {
		if probe.Exists {
			b.add(g, "daemon (C2)", CheckOK, "lock sin poseedor vivo (huérfano): el kernel ya lo liberó — nada que detener")
		} else {
			b.add(g, "daemon (C2)", CheckOK, "el daemon no estaba corriendo")
		}
		return
	}
	pid := probe.HolderPID
	if pid <= 0 || !holderIsAgentwatch(pid, probe.HolderCreateMS, dest) {
		b.add(g, "daemon (C2)", CheckFAIL, fmt.Sprintf(
			"el PID %d posee el lock pero NO se pudo validar como proceso de agentwatch: NO se señaliza (jamás un PID arbitrario) — deténlo manualmente y reintenta", pid))
		return
	}
	// Shutdown elegante primero; la fuerza solo si no soltó el lock.
	_ = stopDaemonPID(pid) // el resultado lo decide el poll del lock, no la llamada
	if pollLockReleased(ps.DaemonLock, 3*time.Second) {
		b.add(g, "daemon (C2)", CheckOK, fmt.Sprintf("daemon detenido con shutdown elegante (PID %d; lock liberado, verificado por sondeo C2)", pid))
		return
	}
	if err := forceKillDaemonPID(pid); err != nil {
		b.add(g, "daemon (C2)", CheckFAIL, fmt.Sprintf("el daemon (PID %d) no soltó el lock tras el reintento forzado: %v", pid, err))
		return
	}
	if pollLockReleased(ps.DaemonLock, 5*time.Second) {
		b.add(g, "daemon (C2)", CheckOK, fmt.Sprintf("daemon detenido (PID %d; elegante no bastó → señal forzada; lock liberado y verificado)", pid))
		return
	}
	b.add(g, "daemon (C2)", CheckFAIL, fmt.Sprintf("el PID %d sigue poseyendo el lock tras la señal: deténlo manualmente", pid))
}

// pollLockReleased sondea hasta que el lock quede libre (el kernel lo libera
// al morir el proceso, C2) o se agote el timeout.
func pollLockReleased(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		probe, err := daemon.ProbeLock(path)
		if err == nil && !probe.Running() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// holderIsAgentwatch valida que el poseedor del lock ES un proceso de
// agentwatch — Encargo 6 (req 2): nombre/exe del poseedor + create_time del
// lock (un PID reutilizado por otro programa NO pasa la comparación de hora
// de creación) — sin verificación positiva NO se señala nunca (jamás matar
// un PID arbitrario). dest es el exe instalado ("" = solo nombre + exe actual).
func holderIsAgentwatch(pid int, createMS int64, dest string) bool {
	if dest != "" {
		if ok, _ := daemon.HolderMatches(pid, createMS, dest); ok {
			return true
		}
	}
	if self, err := selfExePath(); err == nil {
		if ok, _ := daemon.HolderMatches(pid, createMS, self); ok {
			return true
		}
	}
	if ok, _ := daemon.HolderMatches(pid, createMS, ""); ok {
		return true
	}
	return false
}

// ---------------------------------------------------------------- binario

// removeBinaryFile es os.Remove, inyectable para tests: en Windows el SO
// deniega borrar la imagen en ejecución ("Access is denied") y el test de
// mutación simula esa semántica sin necesitar un proceso real corriendo desde
// el fichero.
var removeBinaryFile = os.Remove

// staleSelfSuffix nombra el binario apartado cuando el uninstall corre DESDE el
// propio binario instalado (Windows no deja borrar la imagen en ejecución).
const staleSelfSuffix = ".old"

// renameBinaryFile es os.Rename, inyectable para tests (camino de fallo del
// renombrado del binario en ejecución).
var renameBinaryFile = os.Rename

// selfRunningFrom informa si el binario instalado en dest ES este proceso
// (os.Executable resuelto). Sin esto, `uninstall` ejecutado desde el binario
// instalado intentaba borrarse a sí mismo y fallaba con "Access is denied".
// Exige que dest EXISTA: sin fichero no puede ser la imagen en ejecución.
func selfRunningFrom(dest string) bool {
	if dest == "" || !fileExists(dest) {
		return false
	}
	self, err := selfExePath()
	if err != nil || self == "" {
		return false
	}
	if same, err := sameResolvedPath(self, dest); err == nil && same {
		return true
	}
	return samePathFold(self, dest)
}

// removeBinaryStep borra el binario copiado (y su carpeta si quedó vacía y es
// EXCLUSIVA de agentwatch — JAMÁS una carpeta compartida como ~/.local/bin con
// otras herramientas). Si el uninstall corre DESDE ese mismo binario en
// Windows, lo aparta con rename y deja el borrado diferido (ver
// removeRunningBinaryWindows).
func removeBinaryStep(b *checkBuilder, dest string) {
	g := "uninstall"
	if !fileExists(dest) {
		b.add(g, "binario", CheckINFO, "sin binario en "+dest+" (idempotente)")
		return
	}
	if runtime.GOOS == "windows" && selfRunningFrom(dest) {
		removeRunningBinaryWindows(b, dest)
		return
	}
	if err := removeBinaryFile(dest); err != nil {
		b.add(g, "binario", CheckFAIL, fmt.Sprintf("no se pudo borrar %s: %v — otro proceso lo tiene abierto: ciérralo y reintenta", dest, err))
		return
	}
	b.add(g, "binario", CheckOK, "binario borrado: "+dest+removeEmptyOwnedInstallDir(dest))
}

// removeRunningBinaryWindows resuelve el autoborrado en Windows: el SO no
// permite borrar la imagen del proceso en ejecución, pero SÍ renombrarla. Se
// aparta a <dest>.old y el borrado queda diferido (el fichero sigue bloqueado
// hasta que este proceso termine; lo limpia el siguiente install/uninstall).
// Windows NO sobrescribe en rename: si <dest>.old sigue existiendo (residuo
// bloqueado por otro proceso) se usa un nombre único por PID en vez de fallar.
func removeRunningBinaryWindows(b *checkBuilder, dest string) {
	g := "uninstall"
	// Residuos de intentos anteriores (esos ficheros YA no son la imagen en
	// ejecución; si alguno sigue bloqueado se deja para el próximo arranque).
	if detail := cleanStaleBinary(dest); detail != "" {
		b.add(g, "binario (residuo)", CheckOK, detail)
	}
	stale := dest + staleSelfSuffix
	if fileExists(stale) {
		stale = fmt.Sprintf("%s%s-%d", dest, staleSelfSuffix, os.Getpid())
	}
	if err := renameBinaryFile(dest, stale); err != nil {
		b.add(g, "binario", CheckFAIL, fmt.Sprintf("no se pudo apartar el binario en ejecución %s: %v — ejecuta `agentwatch uninstall` desde OTRA copia del binario", dest, err))
		return
	}
	if err := removeBinaryFile(stale); err == nil {
		b.add(g, "binario", CheckOK, "binario borrado: "+dest+removeEmptyOwnedInstallDir(dest)+" (se apartó la imagen en ejecución antes de borrar)")
		return
	}
	// Windows mantiene bloqueada la imagen renombrada hasta que el proceso sale.
	b.add(g, "binario", CheckOK, fmt.Sprintf("binario apartado a %s: Windows no permite borrar la imagen en ejecución; queda desbloqueado al terminar este proceso y lo borra el siguiente `install`/`uninstall`", stale))
}

// removeEmptyOwnedInstallDir elimina la carpeta del binario SOLO si quedó
// vacía Y es la carpeta EXCLUSIVA de agentwatch: %LOCALAPPDATA%\agentwatch-bin
// en Windows. En POSIX dest vive en ~/.local/bin, compartida con otras
// herramientas: jamás se borra (§1.4).
func removeEmptyOwnedInstallDir(dest string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	installDir, _, err := installDest()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(dest)
	if !samePathFold(dir, installDir) {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return ""
	}
	if err := os.Remove(dir); err != nil {
		return ""
	}
	return "; carpeta " + dir + " eliminada (quedó vacía)"
}

// cleanStaleBinary borra los residuos de un autoborrado anterior
// (<dest>.old y <dest>.old-<pid>). Se llama al empezar install/uninstall: en
// ese momento el proceso que los bloqueaba ya terminó. Devuelve el detalle si
// borró algo ("" si nada, incluido si siguen bloqueados).
func cleanStaleBinary(dest string) string {
	dir := filepath.Dir(dest)
	prefix := filepath.Base(dest) + staleSelfSuffix
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var removed []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if err := removeBinaryFile(p); err == nil {
			removed = append(removed, p)
		}
	}
	if len(removed) == 0 {
		return ""
	}
	detail := "residuo de un uninstall anterior borrado: " + strings.Join(removed, ", ")
	return detail + removeEmptyOwnedInstallDir(dest)
}

// ---------------------------------------------------------------- datos (R8)

// dataStep aplica la política de datos del uninstall: por defecto CONSERVA
// datadir+config (y hash.key); con --purge-data imprime ANTES la advertencia
// R8 y exige confirmación interactiva o --yes.
func dataStep(b *checkBuilder, opts UninstallOptions, in io.Reader, out io.Writer, ps paths.PathSet) error {
	g := "uninstall"
	if !opts.PurgeData {
		b.add(g, "datos", CheckINFO, fmt.Sprintf("CONSERVADOS (default): datadir=%s · config=%s — hash.key se conserva (R8: la correlación de project_hash sigue intacta)", ps.Datadir, ps.ConfigDir))
		return nil
	}
	// Advertencia R8 ANTES de borrar (siempre, incluso con --yes).
	fmt.Fprintln(out, "ADVERTENCIA (R8): borrar hash.key rompe la correlación de project_hash de forma IRREVERSIBLE — los hashes ya persistidos no volverán a correlacionar con una clave futura (por diseño, la clave nunca sale del host).")
	if fileExists(ps.HashKey) {
		fmt.Fprintf(out, "ADVERTENCIA: se va a borrar %s (clave privada de hash local; jamás copiar ni compartir, §6.2).\n", ps.HashKey)
	}
	if !opts.Yes {
		if !isTTYReader(in) {
			return errors.New("uninstall: --purge-data exige confirmación interactiva ('y') o el flag --yes para scripts (R8)")
		}
		fmt.Fprint(out, "¿Borrar datadir + config dir (irreversible)? escribe y/N: ")
		line, _ := bufio.NewReader(in).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes", "s", "si", "sí":
			// confirmado
		default:
			b.add(g, "datos", CheckINFO, "purge-data cancelado: datadir y config CONSERVADOS")
			return nil
		}
	}
	var fallos []string
	for _, dir := range []string{ps.Datadir, ps.ConfigDir} {
		if err := os.RemoveAll(dir); err != nil {
			fallos = append(fallos, fmt.Sprintf("borrando %s: %v", dir, err))
		}
	}
	if len(fallos) > 0 {
		b.add(g, "datos", CheckFAIL, strings.Join(fallos, "; "))
		return nil
	}
	b.add(g, "datos", CheckOK, "datadir y config dir borrados (hash.key incluido — R8: la correlación previa de project_hash quedó irreversible)")
	return nil
}
