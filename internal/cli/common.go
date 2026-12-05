package cli

// Helpers compartidos de los comandos status/doctor/export/watch (§7):
// resolución de rutas + carga de config con el flag persistente --config,
// detección de TTY para los colores por estado, y el sentinela de exit code
// 3 (§7: "3 no instalado/parcial/UNKNOWN persistente").

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"agentwatch/internal/config"
	"agentwatch/internal/paths"
	"agentwatch/internal/redact"
	"github.com/spf13/cobra"
)

// ErrExit3 es el sentinela de exit code 3 (§7): lo maneja cmd/agentwatch
// (main) — el reporte ya fue impreso por el comando; el error NO se imprime
// de nuevo. Lo devuelven status/doctor cuando hay UNKNOWN persistente o
// pendientes críticos, y status en un host sin nada instalado.
var ErrExit3 = errors.New("cli: UNKNOWN persistente / pendientes críticos (§7: exit 3)")

// resolvePathsAndConfig resuelve el PathSet del entorno real y carga la
// config (D8) con el flag persistente --config del root (o la búsqueda
// estándar en <configdir>).
func resolvePathsAndConfig(cmd *cobra.Command) (paths.PathSet, config.Config, error) {
	ps, err := paths.Default()
	if err != nil {
		return paths.PathSet{}, config.Config{}, fmt.Errorf("resolviendo rutas del usuario: %w", err)
	}
	cfgPath, _ := cmd.Flags().GetString("config")
	if strings.TrimSpace(cfgPath) == "" {
		cfgPath, _ = config.FindFile(ps.ConfigDir)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return paths.PathSet{}, config.Config{}, err // D8: config inválida → error claro, nunca defaults silenciosos
	}
	return ps, cfg, nil
}

// isTTY informa si el writer es una terminal (colores por estado, §7: "sin
// color si pipe").
func isTTY(f *os.File) bool {
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}

// colorsEnabled resuelve el modo de color: config status.colors = auto|on|off
// (auto: colores SOLO si stdout es TTY, §7), pisado por el flag --color del
// comando si el usuario lo pasó.
func colorsEnabled(cmd *cobra.Command, cfg config.Config, out *os.File) bool {
	mode := strings.ToLower(strings.TrimSpace(cfg.Status.Colors))
	if mode == "" {
		mode = "auto"
	}
	if f := cmd.Flags().Lookup("color"); f != nil && f.Changed {
		mode = strings.ToLower(strings.TrimSpace(f.Value.String()))
	}
	switch mode {
	case "on", "always":
		return true
	case "off", "never":
		return false
	default:
		return isTTY(out)
	}
}

// fileExists informa si existe y NO es un directorio.
func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// bufferSize devuelve el tamaño del buffer en bytes (0 = no existe).
func bufferSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// bufferSidecars informa la existencia de -wal/-shm del buffer (§5 WAL).
func bufferSidecars(path string) (wal, shm bool) {
	return fileExists(path + "-wal"), fileExists(path + "-shm")
}

// readableFile: ¿el archivo existe y es legible? (checks activos de doctor).
func readableFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// readableDir: ¿el directorio existe y es listable?
func readableDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return err
}

// probeWritableFile: un archivo temporal DENTRO de dir (el datadir es del
// propio agentwatch, principio 1 — jamás se escribe fuera) para verificar
// permisos de escritura reales.
func probeWritableFile(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creando %s: %w", dir, err)
	}
	probe := filepath.Join(dir, ".doctor-write-probe")
	if err := os.WriteFile(probe, []byte("doctor"), 0o600); err != nil {
		return err
	}
	return os.Remove(probe)
}

// Wrappers de alias (doctor reutiliza las primitivas de otros paquetes sin
// duplicar semántica):
var errNoKey = redact.ErrNoKey // "hash.key no existe todavía" (redact §6.2)

func redactLoad(path string) (*redact.Key, error) { return redact.Load(path) }

func pathsExpand(p string) (string, error) { return paths.Expand(p) }

func joinPath(dir, name string) string { return filepath.Join(dir, name) }

func baseNameOf(p string) string { return filepath.Base(p) }
