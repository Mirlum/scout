// Benchmark for writing the dedup state at the generator's scale (§9.4:
// 1000 sources × 1000 turns; the per-source cap leaves 257 usage entries per
// source, see README "Resource budget"): the store is SQLite BY ROWS (Task
// re-scoped 5) and writing is INCREMENTAL (a diff per source — the full tree
// is never materialized, inheriting the guarantee of the streaming Save it
// replaces). The measured case is the FIRST COLD PASS (the parser state
// arrives without a prior: upserts of the 257 live entries per source after
// the cap ≈ 257k rows — equivalent to the Save of the JSON format, which
// measured 211 ms / 36 MB allocated at this scale). With -benchmem it reports
// the bytes allocated per pass.
package aggregate

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/store"
)

func BenchmarkDedupIngestScale94(b *testing.B) {
	pass := func() *parse.JSONLScanResult {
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
		res := pass()
		b.StartTimer()
		d.Ingest(res, nil)
		b.StopTimer()
		if d.entries != 1000*257 {
			b.Fatalf("incorrect scale state: %d entries, want %d (257 per source after the cap)", d.entries, 1000*257)
		}
		s.Close()
	}
}
