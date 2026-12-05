// `agentwatch export` (Â§7/A3, paso 5 Â§12): volcado local del histÃ³rico
// completo (fuera de la ventana activa) a JSONL o CSV, para consumo externo o
// como base del push futuro a la central (post-hito). Sin red: escribe al
// stdout o al archivo indicado, nada mÃ¡s.
//
// Lee samples + samples_rollup + agents (C5: la serie larga sobrevive a la
// poda del crudo a 7 dÃ­as). La salida respeta redact (Â§6.2): todo lo que
// sale ya saliÃ³ redactado en la ESCRITURA â€” los project_hash van COMO HASH
// (jamÃ¡s se intentan resolver) y los attrs son solo-mÃ©tricas; los cursors
// (internos, C4) NO se exportan.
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

	"agentwatch/internal/config"
	"agentwatch/internal/paths"
	"agentwatch/internal/store"
	"github.com/spf13/cobra"
)

// ExportOptions parametriza el volcado.
type ExportOptions struct {
	Format  string // "jsonl" | "csv" (Â§7: [--format jsonl]; --json/--csv son azÃºcares)
	JSON    bool
	CSV     bool
	Since   string // duraciÃ³n ("24h") o fecha RFC3339 (rango de fechas)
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
	ProjectHash   string          `json:"project_hash,omitempty"` // hash, jamÃ¡s ruta (Â§6.2)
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
	Attrs         json.RawMessage `json:"attrs,omitempty"` // ya redactado en la escritura (Â§6.2)
	BucketStartMS int64           `json:"bucket_start_ms,omitempty"`
	TokensIn      int64           `json:"tokens_in,omitempty"`
	TokensOut     int64           `json:"tokens_out,omitempty"`
	CostUSD       *float64        `json:"cost_usd,omitempty"`
	MaxEstado     string          `json:"max_estado,omitempty"`
	SamplesCount  int             `json:"rollup_samples,omitempty"`
}

// csvColumns es la uniÃ³n de columnas del CSV (Â§7/A3: una fila por registro,
// blank donde no aplica).
var csvColumns = []string{
	"kind", "agent_id", "harness", "ts_ms", "ts", "model", "tokens",
	"estado", "confidence", "reason", "cost_usd",
	"tokens_in", "tokens_out", "bucket_start_ms", "max_estado", "rollup_samples",
	"version", "project_hash", "parent_agent_id", "first_seen_ms", "last_seen_ms",
}

func newExportCmd() *cobra.Command {
	var opts ExportOptions
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Volcado local del histÃ³rico (samples + rollup + agents) a JSONL o CSV (Â§7)",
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
					return fmt.Errorf("--json y --csv son excluyentes (Â§7: un solo formato por corrida)")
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
	cmd.Flags().StringVar(&opts.Format, "format", "", "jsonl (default) | csv (Â§7)")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "azÃºcar de --format jsonl")
	cmd.Flags().BoolVar(&opts.CSV, "csv", false, "azÃºcar de --format csv")
	cmd.Flags().StringVar(&opts.Since, "since", "", "lÃ­mite inferior: duraciÃ³n (24h) o fecha RFC3339; vacÃ­o = TODO el histÃ³rico (A3)")
	cmd.Flags().StringVar(&opts.Until, "until", "", "lÃ­mite superior: duraciÃ³n (24h) o fecha RFC3339; vacÃ­o = hasta ahora")
	cmd.Flags().StringVar(&opts.Out, "out", "", "escribe a PATH en lugar de stdout (sin red: disco local)")
	cmd.Flags().StringVar(&opts.Harness, "harness", "", "filtra por harness exacto")
	cmd.Flags().StringVar(&opts.Agent, "agent", "", "filtra por substring del id de agente")
	return cmd
}

// parseRange convierte --since/--until (duraciÃ³n relativa al ahora o fecha
// RFC3339) a epoch ms; 0 = sin lÃ­mite.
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
		return 0, fmt.Errorf("%q no es una duraciÃ³n (24h) ni una fecha RFC3339", v)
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
		// tiene camino frÃ­o); sin buffer no hay histÃ³rico.
		return fmt.Errorf("no hay buffer en %s: corre `agentwatch watch` primero para generar histÃ³rico", ps.Buffer)
	}
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		return err // mensajes claros del store (versiÃ³n futura, D2)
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

	now := time.Now()
	var n int
	switch opts.Format {
	case "jsonl":
		n, err = writeJSONL(out, now, filters, agents, samples, rollups)
	case "csv":
		n, err = writeCSV(out, now, filters, agents, samples, rollups)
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

func writeJSONL(w io.Writer, now time.Time, f store.ExportFilters, agents []store.AgentRow, samples []store.ExportSampleRow, rollups []store.ExportRollupRow) (int, error) {
	enc := json.NewEncoder(w)
	n := 0
	emit := func(r exportRecord) error {
		n++
		return enc.Encode(r)
	}
	header := exportRecord{
		Kind:          "export",
		GeneratedAtMS: now.UnixMilli(),
		SinceMS:       f.SinceMS,
		UntilMS:       f.UntilMS,
	}
	if f.Harness != "" || f.AgentSub != "" {
		header.Filters = map[string]any{"harness": f.Harness, "agent": f.AgentSub}
	}
	if err := emit(header); err != nil {
		return n, err
	}
	for _, a := range agents {
		if err := emit(exportRecord{
			Kind: "agent", AgentID: a.AgentID, Harness: a.Harness, Version: a.Version,
			ProjectHash: a.ProjectHash, ParentAgentID: a.ParentAgentID,
			FirstSeenMS: a.FirstSeen, LastSeenMS: a.LastSeen,
		}); err != nil {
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
			rec.Attrs = json.RawMessage(s.AttrsJSON) // Â§6.2: ya redactado en la escritura; se exporta TAL CUAL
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

func writeCSV(w io.Writer, now time.Time, f store.ExportFilters, agents []store.AgentRow, samples []store.ExportSampleRow, rollups []store.ExportRollupRow) (int, error) {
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
		row(map[string]string{
			"kind": "agent", "agent_id": a.AgentID, "harness": a.Harness,
			"version": a.Version, "project_hash": a.ProjectHash,
			"parent_agent_id": a.ParentAgentID,
			"first_seen_ms":   strconv.FormatInt(a.FirstSeen, 10),
			"last_seen_ms":    strconv.FormatInt(a.LastSeen, 10),
		})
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
