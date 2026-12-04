// Package logging es el sink de logging real del daemon (§7, D8): log/slog
// estructurado a archivo en el datadir (+stderr opcional). Regla D1 (§6.2):
// el log NUNCA lleva contenido de transcript — los errores de parser solo
// registran offset/hash de posición (redact.ParseError). El canario de
// privacidad (§9.2) barre EXACTAMENTE el archivo que este sink escribe.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Options del sink (config.toml [log], §7).
type Options struct {
	// Stderr: además del archivo, replica a stderr (§7: "log a stderr,
	// archivo de log rotado en datadir, post-hito" — la rotación es post-hito).
	Stderr bool
	// Level: "debug" | "info" | "warn" | "error". Vacío → info.
	Level string
}

// Sink es el sink de logging abierto: la función Close cierra el archivo
// (el daemon la llama en el shutdown limpio).
type Sink struct {
	log    *slog.Logger
	closer io.Closer
	path   string
}

// Open abre el sink de logging sobre path (p. ej. <datadir>/agentwatch.log):
// crea el directorio padre si falta, abre en APPEND con permisos de
// solo-usuario (0600 en POSIX; hereda la ACL del datadir en Windows) y
// devuelve un *slog.Logger JSON estructurado.
func Open(path string, opts Options) (*Sink, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("logging: ruta de log vacía")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("logging: creando directorio de log: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("logging: abriendo %s: %w", path, err)
	}
	var w io.Writer = f
	if opts.Stderr {
		w = io.MultiWriter(f, os.Stderr)
	}
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: levelOf(opts.Level)})
	return &Sink{
		log:    slog.New(h),
		closer: f,
		path:   path,
	}, nil
}

// Logger devuelve el *slog.Logger del sink.
func (s *Sink) Logger() *slog.Logger {
	if s == nil || s.log == nil {
		// Sin sink: logger descartado (no debe ocurrir en el daemon; evita
		// nil-deref en wiring de tests).
		return slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return s.log
}

// Path devuelve la ruta del archivo de log (el canario la barre, §9.2).
func (s *Sink) Path() string { return s.path }

// Close cierra el archivo de log (shutdown limpio, §7).
func (s *Sink) Close() error {
	if s == nil || s.closer == nil {
		return nil
	}
	return s.closer.Close()
}

func levelOf(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
