// ColdScan: el barrido del camino frío (A4, §13, §7): `status` sin buffer
// ejecuta UN ciclo de descubrimiento+extracción EN-PROCESO — el MISMO
// pipeline del daemon (manifiestos → parsers → redact) — pero SIN escribir
// nada: ni buffer (PROHIBIDO desde status/doctor/export), ni cursors, ni
// outbox (si el barrido necesita cursor/estado, vive SOLO en memoria de esta
// llamada y muere con ella).
//
// El resultado llega YA redactado (todo pasa por redact, §6.2) y con los
// estados derivados del contrato (§1.5). La re-evaluación de presentación
// (UNKNOWN daemon_not_running: sin daemon vivo NINGUNA lectura muestra OK
// eterno, C1) la hace el caller en internal/cli.
package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/duvango/mirlum/internal/agentloc"
	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/harness/parse"
	"github.com/duvango/mirlum/internal/logging"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/redact"
	"github.com/duvango/mirlum/internal/watcher"
)

// ColdOptions parametriza el barrido frío.
type ColdOptions struct {
	Paths   *paths.PathSet // obligatorio (datadir/hashkey/manifests.d)
	Config  *config.Config // nil = defaults del diseño
	Timeout time.Duration  // tope del barrido (config: status.cold_scan_timeout, A4)
	Log     *logging.Sink  // opcional: el aviso del camino frío va al log; el aviso al usuario lo imprime la CLI
}

// ColdHarness es el resultado del barrido de UN harness (en memoria; jamás
// persistido).
type ColdHarness struct {
	Harness  string
	Strategy string
	Roots    []string // rutas resueltas con datos en este OS (§2.0)

	Samples []model.Sample      // YA redactadas y validadas (frontera de los parsers)
	Agents  []parse.AgentRecord // con parent_agent_id resuelto (D6/X2)

	// Locations (v1.6, punto 3): ubicación del agente en claro SOLO en
	// memoria del barrido (el camino frío NO persiste nada, A4) — la
	// presentación local de status la muestra; el --json solo la lleva con
	// --with-paths. Origen: session_v2.directory (O1) / cwd del JSONL (H3).
	Locations []ColdLocation

	SchemaHash       string
	SchemaKnown      bool
	SchemaIssue      model.StatusReason // "" | schema_drift | schema_unverified (A1)
	SourceUnreadable bool
	UnreadableDetail string // diagnóstico en memoria, sin contenido (D1)

	Errors []string // errores de escaneo (no abortan el barrido: UNKNOWN honesto, ADR-0008)
}

// ColdLocation es la ubicación en memoria de UN agente del camino frío
// (v1.6: session_v2.directory, O1 / cwd del JSONL, H3 — jamás una ruta
// reconstruida desde el slug, R5).
type ColdLocation struct {
	AgentID          string
	WorkingDirectory string
	DisplayName      string
}

// ColdResult es el resultado completo del barrido frío.
type ColdResult struct {
	Harnesses []ColdHarness
	Elapsed   time.Duration
	TimedOut  bool // el tope de config cortó el barrido (§13: objetivo < 30 s)
}

// InstalledCount cuenta los harnesses con datos (D3).
func (r *ColdResult) InstalledCount() int {
	n := 0
	for _, h := range r.Harnesses {
		if len(h.Roots) > 0 {
			n++
		}
	}
	return n
}

// SampleCount cuenta las muestras encontradas.
func (r *ColdResult) SampleCount() int {
	n := 0
	for _, h := range r.Harnesses {
		n += len(h.Samples)
	}
	return n
}

// ColdScan ejecuta el barrido one-shot sin persistir NADA (A4). El límite de
// tiempo aplica entre targets: un archivo individual se lee en streaming
// (R13a) y no se interrumpe a mitad; el corte limpio es por fuente.
func ColdScan(ctx context.Context, opts ColdOptions) (*ColdResult, error) {
	if opts.Paths == nil {
		return nil, fmt.Errorf("daemon: ColdScan exige Paths (datadir del usuario)")
	}
	ps := *opts.Paths
	cfg := config.Defaults()
	if opts.Config != nil {
		cfg = *opts.Config
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = cfg.Status.ColdScanTimeout.D()
	}

	// Clave local de hash (§6.2): se crea en el primer uso (estado PROPIO de
	// mirlum en SU datadir — jamás en el árbol de un harness, principio 1)
	// para que los project_hash del camino frío sean ESTABLES entre corridas.
	// DESVIACIÓN documentada de la regla de §6.2 ("la clave se genera en el
	// primer arranque del DAEMON"): el camino frío de status también genera
	// hash.key en el primer uso — sin ella, dos corridas frías producirían
	// project_hash distintos y la correlación local desaparecería; NADA más
	// se escribe aquí (ni buffer, ni cursors, ni outbox).
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}

	pipelines, errs, err := buildPipelines(ps, key, parseThresholdsOf(cfg))
	if err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}

	start := time.Now()
	res := &ColdResult{}
	// Errores de CARGA de manifiestos (§3.1: deshabilitan solo ese harness):
	// el barrido frío los reporta honestamente como harnesses sin escaneo.
	for file, e := range errs {
		if e == nil {
			continue
		}
		res.Harnesses = append(res.Harnesses, ColdHarness{
			Harness: file, // nombre de archivo (load) o harness (build) — ver buildPipelines
			Errors:  []string{e.Error()},
		})
	}

	scanCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	now := time.Now()
	for _, hp := range pipelines {
		if !hp.installed {
			continue // D3: sin datos no hay nada que barrer (doctor lo lista)
		}
		ch := ColdHarness{Harness: hp.man.Harness, Strategy: hp.man.Strategy, Roots: hp.roots}
		switch hp.man.Strategy {
		case parse.StrategySQLiteTableScan:
			for _, root := range hp.roots {
				if scanCtx.Err() != nil {
					ch.Errors = append(ch.Errors, "barrido interrumpido por tope de tiempo (A4)")
					break
				}
				sr, err := hp.sqlite.Scan(scanCtx, root, now, hp.redactor,
					parse.ScanOptions{KnownSchemaHashes: KnownSchemaHashes})
				if err != nil {
					ch.Errors = append(ch.Errors, fmt.Sprintf("%s: %v", hp.man.Harness, err))
					continue
				}
				absorbSQLite(&ch, sr)
			}
		case parse.StrategyJSONLLineSchema:
			for _, root := range hp.roots {
				for _, slugDir := range targetsOfRoot(hp, root) {
					if scanCtx.Err() != nil {
						ch.Errors = append(ch.Errors, "barrido interrumpido por tope de tiempo (A4)")
						break
					}
					jr, err := hp.jsonl.Scan(slugDir, now, hp.redactor,
						parse.JSONLScanOptions{KnownSchemaHashes: KnownSchemaHashes})
					if err != nil {
						ch.Errors = append(ch.Errors, fmt.Sprintf("%s: %v", hp.man.Harness, err))
						continue
					}
					absorbJSONL(&ch, jr)
				}
			}
		default:
			// json_dir_scan: estrategia de COMPATIBILIDAD (D2) — sin pasadas.
		}
		res.Harnesses = append(res.Harnesses, ch)
		if scanCtx.Err() != nil {
			break
		}
	}
	res.Elapsed = time.Since(start)
	res.TimedOut = scanCtx.Err() != nil
	return res, nil
}

// targetsOfRoot replica los objetivos del ciclo residente (D9): reutiliza
// watcher.Targets (jsonl → dirs de slug; sqlite → el root). El camino frío
// NO arranca fsnotify: solo pide la lista de targets una vez.
func targetsOfRoot(hp *harnessPipeline, root string) []string {
	return watcher.Targets(watcher.Root{Dir: root, Harness: hp.man.Harness, Strategy: hp.man.Strategy})
}

// absorbSQLite agrega el resultado de un scan sqlite al harness frío (los
// Sample/AgentRecord ya salieron por redact — nada se re-redacta).
func absorbSQLite(ch *ColdHarness, sr *parse.SQLiteScanResult) {
	ch.Samples = append(ch.Samples, sr.Samples...)
	ch.Agents = append(ch.Agents, sr.Agents...)
	// Locations (v1.6): res.Sessions/res.Agents index-alineados; la ruta en
	// claro vive SOLO en memoria de este barrido (el camino frío no escribe).
	for i := range sr.Sessions {
		dir := sr.Sessions[i].Directory
		if strings.TrimSpace(dir) == "" {
			continue // "(desconocida)" es de presentación (R5)
		}
		ch.Locations = append(ch.Locations, ColdLocation{
			AgentID:          sr.Agents[i].AgentID,
			WorkingDirectory: dir,
			DisplayName:      agentloc.Display(dir, sr.Agents[i].AgentID),
		})
	}
	if sr.SchemaHash != "" {
		ch.SchemaHash = sr.SchemaHash
		ch.SchemaKnown = sr.SchemaKnown
	}
	if sr.SchemaIssue != "" {
		ch.SchemaIssue = sr.SchemaIssue
	}
	if sr.SourceUnreadable {
		ch.SourceUnreadable = true
		if sr.UnreadableDetail != "" {
			ch.UnreadableDetail = sr.UnreadableDetail
		}
	}
}

// absorbJSONL agrega el resultado de un scan jsonl al harness frío.
func absorbJSONL(ch *ColdHarness, jr *parse.JSONLScanResult) {
	ch.Samples = append(ch.Samples, jr.Samples...)
	ch.Agents = append(ch.Agents, jr.Agents...)
	// Locations (v1.6): cwd de las líneas (H3) SOLO en memoria de este
	// barrido; fuente sin cwd → sin ubicación (R5: jamás desde el slug).
	for _, f := range jr.Files {
		st := jr.States[f.Fuente]
		if st == nil || strings.TrimSpace(st.CWD) == "" {
			continue
		}
		ch.Locations = append(ch.Locations, ColdLocation{
			AgentID:          f.AgentID,
			WorkingDirectory: st.CWD,
			DisplayName:      agentloc.Display(st.CWD, f.AgentID),
		})
	}
	if jr.SchemaHash != "" {
		ch.SchemaHash = jr.SchemaHash
		ch.SchemaKnown = jr.SchemaKnown
	}
	if jr.SchemaIssue != "" {
		ch.SchemaIssue = jr.SchemaIssue
	}
	if jr.SourceUnreadable {
		ch.SourceUnreadable = true
		if jr.UnreadableDetail != "" {
			ch.UnreadableDetail = jr.UnreadableDetail
		}
	}
}
