// `mirlum export` (§7/A3, paso 5 §12): volcado local del histórico
// completo (fuera de la ventana activa) a JSONL o CSV, para consumo externo o
// como base del push futuro a la central (post-hito). Sin red: escribe al
// stdout o al archivo indicado, nada más.
//
// Lee samples + samples_rollup + agents (C5: la serie larga sobrevive a la
// poda del crudo a 7 días). La salida respeta redact (§6.2): todo lo que
// sale ya salió redactado en la ESCRITURA — los project_hash van COMO HASH
// (jamás se intentan resolver) y los attrs son solo-métricas; los cursors
// (internos, C4) NO se exportan. Rutas (v1.6, punto 3): el export NO lleva
// rutas por defecto (paths.path_policy = hash, como hoy); basename → solo
// la carpeta del proyecto; clear → ruta completa (con advertencia de
// privacidad). La política NUNCA toca status local ni agent_locations.
package cli

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/duvango/mirlum/internal/agentloc"
	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/paths"
	"github.com/duvango/mirlum/internal/store"
	"github.com/spf13/cobra"
)

// ExportOptions parametriza el volcado.
type ExportOptions struct {
	Format  string // "jsonl" | "csv" (§7: [--format jsonl]; --json/--csv son azúcares)
	JSON    bool
	CSV     bool
	Since   string // duración ("24h") o fecha RFC3339 (rango de fechas)
	Until   string
	Out     string
	Harness string
	Agent   string
}

// exportRecord es UNA fila del volcado JSONL (kind discrimina el tipo).
type exportRecord struct {
	Kind          string          `json:"kind"` // export | agent | sample | rollup
	GeneratedAtMS int64           `json:"generated_at_ms,omitempty"`
	SinceMS       int64           `json:"since_ms,omitempty"`
	UntilMS       int64           `json:"until_ms,omitempty"`
	Filters       map[string]any  `json:"filters,omitempty"`
	AgentID       string          `json:"agent_id,omitempty"`
	Harness       string          `json:"harness,omitempty"`
	Version       string          `json:"version,omitempty"`
	ProjectHash   string          `json:"project_hash,omitempty"` // hash, jamás ruta (§6.2)
	ParentAgentID string          `json:"parent_agent_id,omitempty"`
	FirstSeenMS   int64           `json:"first_seen_ms,omitempty"`
	LastSeenMS    int64           `json:"last_seen_ms,omitempty"`
	TsMS          int64           `json:"ts_ms,omitempty"`
	Ts            string          `json:"ts,omitempty"` // RFC3339
	Model         string          `json:"model,omitempty"`
	Tokens        *int64          `json:"tokens,omitempty"`
	Estado        string          `json:"estado,omitempty"`
	Confidence    string          `json:"confidence,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	Attrs         json.RawMessage `json:"attrs,omitempty"` // ya redactado en la escritura (§6.2)
	BucketStartMS int64           `json:"bucket_start_ms,omitempty"`
	TokensIn      int64           `json:"tokens_in,omitempty"`
	TokensOut     int64           `json:"tokens_out,omitempty"`
	CostUSD       *float64        `json:"cost_usd,omitempty"`
	MaxEstado     string          `json:"max_estado,omitempty"`
	SamplesCount  int             `json:"rollup_samples,omitempty"`
	// WorkingDirectory/DisplayName (v1.6, punto 3): SOLO con
	// paths.path_policy != hash (default = sin rutas, como hoy). El valor
	// sale TRANSFORMADO por la política (basename = solo carpeta; clear =
	// ruta completa); JAMÁS sale la ruta sin pedirlo explícitamente.
	WorkingDirectory string `json:"working_directory,omitempty"`
	DisplayName      string `json:"display_name,omitempty"`
	// ContractVersion (paso 2, RF-0.11/RNF-08): versión del contrato de
	// salida --json. SOLO la cabecera kind="export" la lleva (valor
	// ContractVersion); los registros de datos (agent/sample/rollup) NO la
	// repiten: es JSONL y el contrato lo declara la cabecera. Por eso lleva
	// omitempty — es la EXCEPCIÓN a la regla "siempre presente" del resto
	// de superficies --json: un registro de datos la deja vacía y se omite
	// de la línea. Al FINAL para no alterar el orden de las claves
	// existentes.
	ContractVersion string `json:"contract_version,omitempty"`
}

// csvColumns es la unión de columnas del CSV (§7/A3: una fila por registro,
// blank donde no aplica). v1.6: working_directory/display_name solo se
// llenan cuando paths.path_policy lo permite (hash → blank).
var csvColumns = []string{
	"kind", "agent_id", "harness", "ts_ms", "ts", "model", "tokens",
	"estado", "confidence", "reason", "cost_usd",
	"tokens_in", "tokens_out", "bucket_start_ms", "max_estado", "rollup_samples",
	"version", "project_hash", "parent_agent_id", "first_seen_ms", "last_seen_ms",
	"working_directory", "display_name",
}

func newExportCmd() *cobra.Command {
	var opts ExportOptions
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Volcado local del histórico (samples + rollup + agents) a JSONL o CSV (§7)",
		RunE: func(c *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(c)
			if err != nil {
				return err
			}
			opts.JSON, _ = c.Flags().GetBool("json")
			if opts.JSON {
				opts.Format = "jsonl"
			}
			if opts.CSV {
				if opts.Format == "jsonl" && opts.JSON {
					return fmt.Errorf("--json y --csv son excluyentes (§7: un solo formato por corrida)")
				}
				opts.Format = "csv"
			}
			if opts.Format == "" {
				opts.Format = "jsonl"
			}
			if opts.Format != "jsonl" && opts.Format != "csv" {
				return fmt.Errorf("--format %q no conocido: jsonl|csv", opts.Format)
			}
			return runExport(c.Context(), ps, cfg, opts, os.Stdout, os.Stderr)
		},
	}
	cmd.Flags().StringVar(&opts.Format, "format", "", "jsonl (default) | csv (§7)")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "azúcar de --format jsonl")
	cmd.Flags().BoolVar(&opts.CSV, "csv", false, "azúcar de --format csv")
	cmd.Flags().StringVar(&opts.Since, "since", "", "límite inferior: duración (24h) o fecha RFC3339; vacío = TODO el histórico (A3)")
	cmd.Flags().StringVar(&opts.Until, "until", "", "límite superior: duración (24h) o fecha RFC3339; vacío = hasta ahora")
	cmd.Flags().StringVar(&opts.Out, "out", "", "escribe a PATH en lugar de stdout (sin red: disco local)")
	cmd.Flags().StringVar(&opts.Harness, "harness", "", "filtra por harness exacto")
	cmd.Flags().StringVar(&opts.Agent, "agent", "", "filtra por substring del id de agente")
	return cmd
}

// parseRange convierte --since/--until (duración relativa al ahora o fecha
// RFC3339) a epoch ms; 0 = sin límite.
func parseRange(now time.Time, since, until string) (int64, int64, error) {
	conv := func(v string) (int64, error) {
		if strings.TrimSpace(v) == "" {
			return 0, nil
		}
		if d, err := time.ParseDuration(v); err == nil {
			return now.Add(-d).UnixMilli(), nil
		}
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t.UnixMilli(), nil
		}
		return 0, fmt.Errorf("%q no es una duración (24h) ni una fecha RFC3339", v)
	}
	s, err := conv(since)
	if err != nil {
		return 0, 0, fmt.Errorf("--since: %w", err)
	}
	u, err := conv(until)
	if err != nil {
		return 0, 0, fmt.Errorf("--until: %w", err)
	}
	return s, u, nil
}

func runExport(ctx context.Context, ps paths.PathSet, cfg config.Config, opts ExportOptions, stdout io.Writer, stderr io.Writer) error {
	if !fileExists(ps.Buffer) {
		// Mensaje claro (nunca stacktrace): export NO escanea (solo status
		// tiene camino frío); sin buffer no hay histórico.
		return fmt.Errorf("no hay buffer en %s: corre `mirlum watch` primero para generar histórico", ps.Buffer)
	}
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		return err // mensajes claros del store (versión futura, D2)
	}
	defer st.Close()

	sinceMS, untilMS, err := parseRange(time.Now(), opts.Since, opts.Until)
	if err != nil {
		return err
	}
	filters := store.ExportFilters{Harness: opts.Harness, AgentSub: opts.Agent, SinceMS: sinceMS, UntilMS: untilMS}

	var out io.Writer = stdout
	if opts.Out != "" {
		f, err := os.Create(opts.Out)
		if err != nil {
			return fmt.Errorf("creando --out %s: %w", opts.Out, err)
		}
		defer f.Close()
		out = f
	}

	agents, err := st.LoadExportAgents(ctx, filters)
	if err != nil {
		return err
	}
	samples, err := st.LoadExportSamples(ctx, filters)
	if err != nil {
		return err
	}
	rollups, err := st.LoadExportRollup(ctx, filters)
	if err != nil {
		return err
	}
	// agent_locations (v1.6, LOCAL-ONLY): la ÚNICA fuente de rutas para el
	// export. La política paths.path_policy (SOLO export/push futuro; nunca
	// status local) decide si viajan y en qué forma: hash (default) → sin
	// rutas (como hoy), basename → solo la carpeta, clear → ruta completa.
	policy := strings.ToLower(strings.TrimSpace(cfg.Paths.PathPolicy))
	if policy == "" {
		policy = "hash"
	}
	locations, err := st.LoadAgentLocations(ctx)
	if err != nil {
		return err
	}
	if policy == "clear" {
		fmt.Fprintln(stderr, "ADVERTENCIA de privacidad (v1.6): paths.path_policy = clear — el export lleva rutas de proyecto EN CLARO (nombres de usuario/clientes/repos); cualquier destino del volcado las recibe tal cual (§6.2)")
	}

	now := time.Now()
	var n int
	switch opts.Format {
	case "jsonl":
		n, err = writeJSONL(out, now, filters, agents, samples, rollups, locations, policy)
	case "csv":
		n, err = writeCSV(out, now, filters, agents, samples, rollups, locations, policy)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "export: %d registro(s) (%d agents, %d samples, %d rollup) -> %s\n",
		n, len(agents), len(samples), len(rollups), destino(opts.Out))
	return nil
}

func destino(outPath string) string {
	if outPath != "" {
		return outPath
	}
	return "stdout"
}

// pathFields aplica paths.path_policy (v1.6, punto 3) SOLO al export:
//
//	hash     → sin campos de ruta (default: como hoy, §6.2);
//	basename → working_directory = nombre de la carpeta (+ display_name);
//	clear    → working_directory = ruta completa (+ display_name).
//
// La política JAMÁS toca status local ni agent_locations (LOCAL-ONLY).
func pathFields(policy, dir, displayName string) (wd, dn string) {
	switch policy {
	case "basename":
		return agentloc.Basename(dir), displayName
	case "clear":
		return dir, displayName
	default: // hash (y cualquier valor futuro): como hoy — sin rutas
		return "", ""
	}
}

func writeJSONL(w io.Writer, now time.Time, f store.ExportFilters, agents []store.AgentRow, samples []store.ExportSampleRow, rollups []store.ExportRollupRow, locations map[string]store.AgentLocation, policy string) (int, error) {
	enc := json.NewEncoder(w)
	n := 0
	emit := func(r exportRecord) error {
		n++
		return enc.Encode(r)
	}
	header := exportRecord{
		Kind:            "export",
		ContractVersion: ContractVersion,
		GeneratedAtMS:   now.UnixMilli(),
		SinceMS:         f.SinceMS,
		UntilMS:         f.UntilMS,
	}
	if f.Harness != "" || f.AgentSub != "" {
		header.Filters = map[string]any{"harness": f.Harness, "agent": f.AgentSub}
	}
	if err := emit(header); err != nil {
		return n, err
	}
	for _, a := range agents {
		rec := exportRecord{
			Kind: "agent", AgentID: a.AgentID, Harness: a.Harness, Version: a.Version,
			ProjectHash: a.ProjectHash, ParentAgentID: a.ParentAgentID,
			FirstSeenMS: a.FirstSeen, LastSeenMS: a.LastSeen,
		}
		if loc, ok := locations[a.AgentID]; ok {
			// v1.6: los campos de ruta SOLO si path_policy lo permite.
			rec.WorkingDirectory, rec.DisplayName = pathFields(policy, loc.WorkingDirectory, loc.DisplayName)
		}
		if err := emit(rec); err != nil {
			return n, err
		}
	}
	for _, s := range samples {
		rec := exportRecord{
			Kind: "sample", AgentID: s.AgentID, Harness: s.Harness,
			TsMS: s.Ts, Ts: time.UnixMilli(s.Ts).UTC().Format(time.RFC3339),
			Model: s.Model, Estado: s.Estado, Confidence: s.Confidence,
			Reason: store.StatusReasonOf(s.AttrsJSON),
		}
		if s.Tokens.Valid {
			t := s.Tokens.Int64
			rec.Tokens = &t
		}
		if s.AttrsJSON != "" {
			rec.Attrs = json.RawMessage(s.AttrsJSON) // §6.2: ya redactado en la escritura; se exporta TAL CUAL
		}
		if err := emit(rec); err != nil {
			return n, err
		}
	}
	for _, r := range rollups {
		rec := exportRecord{
			Kind: "rollup", AgentID: r.AgentID, Harness: r.Harness,
			BucketStartMS: r.BucketStart,
			TokensIn:      r.TokensIn, TokensOut: r.TokensOut,
			MaxEstado: r.MaxEstado, SamplesCount: r.Samples,
		}
		if r.Cost.Valid {
			c := r.Cost.Float64
			rec.CostUSD = &c
		}
		if err := emit(rec); err != nil {
			return n, err
		}
	}
	return n, nil
}

func writeCSV(w io.Writer, now time.Time, f store.ExportFilters, agents []store.AgentRow, samples []store.ExportSampleRow, rollups []store.ExportRollupRow, locations map[string]store.AgentLocation, policy string) (int, error) {
	cw := csv.NewWriter(w)
	n := 0
	if err := cw.Write(csvColumns); err != nil {
		return n, err
	}
	n++
	row := func(vals map[string]string) {
		out := make([]string, len(csvColumns))
		for i, c := range csvColumns {
			out[i] = vals[c]
		}
		_ = cw.Write(out)
		n++
	}
	// Cabecera de export como fila kind=export.
	row(map[string]string{"kind": "export",
		"ts_ms": strconv.FormatInt(now.UnixMilli(), 10),
	})
	for _, a := range agents {
		vals := map[string]string{
			"kind": "agent", "agent_id": a.AgentID, "harness": a.Harness,
			"version": a.Version, "project_hash": a.ProjectHash,
			"parent_agent_id": a.ParentAgentID,
			"first_seen_ms":   strconv.FormatInt(a.FirstSeen, 10),
			"last_seen_ms":    strconv.FormatInt(a.LastSeen, 10),
		}
		// v1.6: working_directory/display_name SOLO si path_policy lo permite
		// (hash → blank; nunca una ruta sin pedirlo explícitamente).
		if loc, ok := locations[a.AgentID]; ok {
			vals["working_directory"], vals["display_name"] = pathFields(policy, loc.WorkingDirectory, loc.DisplayName)
		}
		row(vals)
	}
	for _, s := range samples {
		vals := map[string]string{
			"kind": "sample", "agent_id": s.AgentID, "harness": s.Harness,
			"ts_ms": strconv.FormatInt(s.Ts, 10),
			"ts":    time.UnixMilli(s.Ts).UTC().Format(time.RFC3339),
			"model": s.Model, "estado": s.Estado, "confidence": s.Confidence,
			"reason": store.StatusReasonOf(s.AttrsJSON),
		}
		if s.Tokens.Valid {
			vals["tokens"] = strconv.FormatInt(s.Tokens.Int64, 10)
		}
		row(vals)
	}
	for _, r := range rollups {
		vals := map[string]string{
			"kind": "rollup", "agent_id": r.AgentID, "harness": r.Harness,
			"bucket_start_ms": strconv.FormatInt(r.BucketStart, 10),
			"tokens_in":       strconv.FormatInt(r.TokensIn, 10),
			"tokens_out":      strconv.FormatInt(r.TokensOut, 10),
			"max_estado":      r.MaxEstado,
			"rollup_samples":  strconv.Itoa(r.Samples),
		}
		if r.Cost.Valid {
			vals["cost_usd"] = strconv.FormatFloat(r.Cost.Float64, 'f', -1, 64)
		}
		row(vals)
	}
	cw.Flush()
	return n, cw.Error()
}
