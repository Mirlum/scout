// Benchmark de la escritura del estado de dedup a la escala del generador
// §9.4 (1000 fuentes × 1000 turnos; el cap por fuente deja 257 entradas de
// usage por fuente, ver README "Presupuesto de recursos"): el ALMACÉN es
// SQLite POR FILAS (Encargo re-acotado 5) y la escritura es INCREMENTAL
// (dif por fuente — el árbol jamás se materializa, heredando la garantía
// del Save streaming que reemplaza). El caso medido es la PRIMERA PASADA
// FRÍA (el estado del parser llega sin prior: upserts de las 257 entradas
// vivas por fuente tras el cap ≈ 257k filas — el equivalente al Save del
// formato JSON, que medía 211 ms / 36 MB asignados a esta escala). Con
// -benchmem reporta los bytes asignados por la pasada.
package aggregate

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/duvango/mirlum/internal/harness/parse"
	"github.com/duvango/mirlum/internal/store"
)

func BenchmarkDedupIngestEscala94(b *testing.B) {
	pasada := func() *parse.JSONLScanResult {
		res := &parse.JSONLScanResult{States: map[string]*parse.JSONLSourceState{}}
		for i := 0; i < 1000; i++ {
			f := fmt.Sprintf("%08x-0000-4000-8000-%012x.jsonl", i+1, i+1)
			st := &parse.JSONLSourceState{
				Fuente: f, Usage: map[string]parse.JSONLUsage{},
				SpawnedAgents: map[string]struct{}{},
				LastSeenMS:    int64(1_700_000_000_000) + int64(i),
			}
			for k := 0; k < 1000; k++ {
				st.Usage[fmt.Sprintf("msg-%08x-%06d", i+1, k)] =
					parse.JSONLUsage{InputTokens: int64(1000 + k%900), OutputTokens: int64(100 + k%300)}
			}
			res.States[f] = st
		}
		return res
	}
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		s, err := store.Open(filepath.Join(b.TempDir(), fmt.Sprintf("buffer-%d.db", i)), store.ModeWriter)
		if err != nil {
			b.Fatal(err)
		}
		d := NewDedupStateStore(s, "", 512, 0)
		res := pasada()
		b.StartTimer()
		d.Ingest(res, nil)
		b.StopTimer()
		if d.entries != 1000*257 {
			b.Fatalf("estado de escala incorrecto: %d entradas, want %d (257 por fuente tras el cap)", d.entries, 1000*257)
		}
		s.Close()
	}
}
