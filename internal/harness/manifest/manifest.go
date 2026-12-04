package manifest

import (
	"embed"
	"io/fs"
)

//go:embed manifests/*.yaml
var embedded embed.FS

// Embedded expone los manifiestos embebidos del binario (§3.1).
func Embedded() fs.FS { return embedded }

// Manifest es el manifiesto consolidado (§3.1, formato v1.1).
type Manifest struct {
	Harness      string              `yaml:"harness"`          // claude-code | opencode | hermes
	Versions     []string            `yaml:"versions"`         // rangos; CADA versión se valida por fixtures (§9.1)
	Paths        map[string][]string `yaml:"paths"`            // directorios raíz por OS (linux|darwin|windows): el watcher vigila DIRECTORIOS (D9)
	Strategy     string              `yaml:"strategy"`         // jsonl_line_schema | sqlite_table_scan | json_dir_scan (§3.1)
	Params       map[string]any      `yaml:"params,omitempty"` // parámetros de la estrategia
	Allow        []string            `yaml:"allow"`            // allowlist: todo lo demás se descarta en redact (§6.2)
	Hash         []string            `yaml:"hash"`             // campos que redact convierte a hash con la clave local (§6.2)
	Capabilities []string            `yaml:"capabilities"`     // luego: pause, switch_model (§4)
	Exec         *string             `yaml:"exec"`             // null en hito 1; != null → rechazado al cargar (§3.2)
}

// TODO(M1.3, §12 paso 3): carga + validación estricta (un manifiesto inválido
// deshabilita solo ese harness, §3.1) y overrides desde
// ~/.config/agentwatch/manifests.d/*.yaml (ADR-0007) con precedencia sobre los
// embebidos. Un manifiesto con `exec:` != null se rechaza (§3.2).
