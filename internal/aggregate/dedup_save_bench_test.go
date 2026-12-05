// Benchmark del Save del estado de dedup a la escala del generador §9.4
// (1000 fuentes; el cap por fuente deja 257 entradas de usage por fuente,
// ver README "Presupuesto de recursos"): el guardado es STREAMING (v1.5,
// presupuesto §9.4) — la memoria acotada es UNA fuente, el árbol jamás se
// materializa. Con -benchmem reporta los bytes asignados por Save.
package aggregate

import (
	"fmt"
	"path/filepath"
	"testing"

	"agentwatch/internal/harness/parse"
)

func BenchmarkDedupSaveEscala94(b *testing.B) {
	d := NewDedupStateStore(filepath.Join(b.TempDir(), "parser_state.json"), 512, 0)
	for i := 0; i < 1000; i++ {
		f := fmt.Sprintf("%08x-0000-4000-8000-%012x.jsonl", i+1, i+1)
		st := &parse.JSONLSourceState{
			Fuente: f, Usage: map[string]parse.JSONLUsage{}, SpawnedAgents: map[string]struct{}{},
			LastSeenMS: int64(1_700_000_000_000 + i),
		}
		for k := 0; k < 1000; k++ {
			st.Usage[fmt.Sprintf("msg-%08x-%06d", i+1, k)] =
				parse.JSONLUsage{InputTokens: int64(1000 + k%900), OutputTokens: int64(100 + k%300)}
		}
		d.Ingest(&parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{f: st}}, nil)
	}
	if d.entries != 1000*257 {
		b.Fatalf("estado de escala incorrecto: %d entradas, want %d (257 por fuente tras el cap)", d.entries, 1000*257)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := d.Save(); err != nil {
			b.Fatal(err)
		}
	}
}
