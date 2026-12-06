// Package agentloc: nombre legible y ubicación del agente (v1.6, punto 3 del
// encargo). Helpers PUROS de presentación/paths compartidos por el pipeline
// (que persiste agent_locations, LOCAL-ONLY §5) y la CLI (que presenta la
// tabla local de status). Sin dependencias: ni store ni manifiestos.
//
// Reglas del diseño que este paquete materializa:
//
//   - display_name = nombre de la CARPETA del proyecto + id corto de sesión
//     (p. ej. "mi-proyecto b3f5F"). El título de la sesión NO se usa: en
//     opencode lo genera un LLM a partir del contenido (verificado en el
//     host: 84/84 títulos poblados, ninguno igual al primer prompt; y en el
//     código fuente: SessionTitle.Service / generateTitle(content)) → es
//     contenido derivado del prompt, no metadato puro del usuario (v1.6).
//   - La ruta del proyecto JAMÁS se reconstruye decodificando un slug
//     (R5/H4: irreversible y colisionable); solo se presenta la que la
//     fuente dio (opencode session_v2.directory, claude-code cwd del JSONL).
//   - ShortHome reemplaza el home del usuario por "~" SOLO en la tabla local
//     de status: el --json de status lleva la ruta SOLO con --with-paths
//     (§7 v1.6: un JSON compartido no filtra rutas por accidente).
package agentloc

import (
	"path"
	"strings"
)

// ShortIDLen es el largo del id corto de sesión en el nombre legible
// (últimos N runes del id nativo; 5 como en el ejemplo del encargo "b3f5F").
const ShortIDLen = 5

// ShortSessionID extrae el id corto de sesión del agent_id
// '<harness>:<fuente-segura>:<id-nativo>' (C4): el segmento final, truncado
// a sus últimos ShortIDLen runes.
func ShortSessionID(agentID string) string {
	id := agentID
	if i := strings.LastIndexByte(id, ':'); i >= 0 {
		id = id[i+1:]
	}
	r := []rune(id)
	if len(r) <= ShortIDLen {
		return id
	}
	return string(r[len(r)-ShortIDLen:])
}

// Basename devuelve el nombre de la carpeta final de una ruta con
// separadores de cualquier estilo (forward-slashes O1, backslashes Windows).
// Ruta vacía → "".
func Basename(dir string) string {
	d := strings.TrimSpace(dir)
	if d == "" {
		return ""
	}
	return path.Base(strings.ReplaceAll(d, "\\", "/"))
}

// Display construye el nombre legible: "<carpeta-del-proyecto> <id-corto>".
// Sin ruta conocida → solo el id corto (nunca una ruta reconstruida, R5).
func Display(dir, agentID string) string {
	sid := ShortSessionID(agentID)
	base := Basename(dir)
	if base == "" || base == "/" {
		return sid
	}
	return base + " " + sid
}

// ShortHome reemplaza el home del usuario por "~" para la presentación LOCAL
// (tabla de status). Si la ruta no vive bajo el home, se devuelve tal cual.
// Ambos lados se comparan en forward-slashes (O1: opencode usa "/" incluso
// en Windows; cwd de claude-code puede venir con "\").
func ShortHome(dir, home string) string {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(home) == "" {
		return dir
	}
	d := strings.TrimSuffix(strings.ReplaceAll(dir, "\\", "/"), "/")
	h := strings.TrimSuffix(strings.ReplaceAll(home, "\\", "/"), "/")
	if d == h {
		return "~"
	}
	if strings.HasPrefix(d, h+"/") {
		return "~" + d[len(h):]
	}
	return dir
}
