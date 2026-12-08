package cli

// Plantillas y helpers PUROS del arranque automático por usuario (§1.4):
// unidad `systemd --user` (Linux), LaunchAgent plist (macOS) y líneas de PATH
// en el rc del shell (POSIX). Sin build tag: los golden tests corren en las
// tres plataformas (la EJECUCIÓN real de systemctl/launchctl queda en los
// archivos por-plataforma y se verifica por CI — [A VERIFICAR por CI]).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// systemdUnitContent genera la unidad systemd --user (plantilla del README):
// ExecStart con %h (home del USUARIO al cargar la unidad) cuando el binario
// vive bajo home, ruta literal si no. Restart=on-failure + RestartSec
// (Encargo 6, req 4: SUPERVISIÓN — si el daemon muere de forma abrupta,
// systemd lo relanza: hasta 3 reintentos, 5 s entre intentos; el
// RestartSec evita el bucle cerrado en 100 ms default) + WantedBy
// default.target (sesión del usuario, jamás del sistema).
func systemdUnitContent(exe, home string) string {
	ref := exeRefForUnit(exe, home)
	return fmt.Sprintf(`[Unit]
Description=Observador local de agentes de IA (agentwatch)

[Service]
ExecStart=%s watch
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
`, ref)
}

// exeRefForUnit: si exe cuelga de home → "%h/<rel>" con slashes POSIX; si no,
// la ruta literal.
func exeRefForUnit(exe, home string) string {
	if home == "" {
		return exe
	}
	rel, err := filepath.Rel(home, exe)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return exe
	}
	return "%h/" + filepath.ToSlash(rel)
}

// launchdPlistContent genera el LaunchAgent (esqueleto del README; Label
// com.agentwatch — el plist vive en ~/Library/LaunchAgents/com.agentwatch.plist).
// Encargo 6 (req 4, semántica verificada y AJUSTADA): el scaffold llevaba
// KeepAlive=<true/> — ESO repite el job SIEMPRE (incluso tras una salida
// LIMPIA: shutdown por SIGTERM), que no es reinicio al fallar. La semántica
// correcta es KeepAlive={SuccessfulExit=false}: launchd relanza el daemon
// SOLO si terminó con exit ≠ 0 (crash, pánico → exit 70) — una salida
// limpia (SIGTERM/uninstall) NO se repite. RunAtLoad se conserva (arranque
// al iniciar la sesión).
func launchdPlistContent(exe string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.agentwatch</string>
  <key>ProgramArguments</key>
  <array>
    <string>` + xmlEscape(exe) + `</string>
    <string>watch</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key><false/>
  </dict>
</dict>
</plist>
`
}

// xmlEscape escapa los cinco caracteres XML básicos (rutas con & o <).
func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// ---------------------------------------------------------------- rc del shell (POSIX)

// rcLineFor: la línea que `install` anota en el rc del shell (POSIX) para el
// PATH del usuario. Lleva el directorio LITERAL y un marcador "# agentwatch"
// para que uninstall borre SOLO esa línea (jamás limpiar el rc entero).
func rcLineFor(dir string) string {
	return fmt.Sprintf("export PATH=\"%s:$PATH\"  # agentwatch (install)", dir)
}

// Marcador que acompaña TODA línea anotada por install (y solo ellas): el
// borrado y la detección matchean por MARCADOR + dir, jamás por mera
// contención del dir (una línea del usuario que mencione el dir — alias,
// comentario, otro export PATH — JAMÁS matchea).
const rcMarker = "# agentwatch (install)"

// rcLineAnnotated: ¿l es UNA línea anotada por install para dir? Debe llevar
// el marcador Y el dir.
func rcLineAnnotated(l, dir string) bool {
	return strings.Contains(l, rcMarker) && strings.Contains(l, dir)
}

// rcHasDir: ¿hay alguna línea anotada por install (marcador + dir)? Una
// línea del usuario que mencione el dir SIN el marcador no cuenta: install
// la ignora y añade la suya (no la trata como ya anotada).
func rcHasDir(lines []string, dir string) bool {
	for _, l := range lines {
		if rcLineAnnotated(l, dir) {
			return true
		}
	}
	return false
}

// rcWithLine añade la línea del PATH si no está (devuelve el slice y si cambió).
// Una SOLA línea con el dir + marcador "# agentwatch": así uninstall la
// encuentra y la revierte exacta (mutación-reversión).
func rcWithLine(lines []string, dir string) ([]string, bool) {
	if rcHasDir(lines, dir) {
		return lines, false
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines...)
	out = append(out, rcLineFor(dir))
	return out, true
}

// rcWithoutDir quita SOLO las líneas anotadas por install (marcador
// "# agentwatch (install)" + dir; jamás el resto del rc — una línea del
// usuario que mencione el dir sin marcador no se borra jamás); devuelve el
// slice resultante y si cambió.
func rcWithoutDir(lines []string, dir string) ([]string, bool) {
	if !rcHasDir(lines, dir) {
		return lines, false
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if rcLineAnnotated(l, dir) {
			continue
		}
		out = append(out, l)
	}
	return out, true
}

// pathContainsDir: ¿el PATH de la sesión (separador del OS) ya contiene dir?
func pathContainsDir(pathEnv, dir string) bool {
	for _, e := range strings.Split(pathEnv, string(os.PathListSeparator)) {
		if samePathFold(e, dir) {
			return true
		}
	}
	return false
}
