package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/aggregate"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
)

// TestEventPathWritesOnlyChangedSources (§9.4 budget, event path):
//
// The watcher watches DIRECTORIES (D9) but reports WHICH file changed: the
// event path scans only the reported sources. Under an event storm the
// amplification of scanning the WHOLE slug dir was the dominant cost of the
// daemon: every untouched source of the dir was listed, stat'ed, opened and
// closed, its accumulated state copied (H1), re-ingested and written again
// (sample + agent + cursor + location) — one row per source, for sources
// whose data had not changed at all.
//
// The event path therefore emits ONLY the sources that produced new data
// (JSONLScanOptions.OnlyChanged + the daemon's soloCambiados flag): the
// accumulated values of an untouched source are identical, so re-writing
// them costs a row per source and carries no information. The periodic
// cycle keeps its §6.1 contract: one sample per session per cycle.
//
// The test pins three properties:
//  1. the periodic cycle writes one sample per session (4 sources);
//  2. an event pass with NO change writes NOTHING (no sample, no cursor
//     rewrite, no location) — the mutation "ignore OnlyChanged" makes it
//     write 4 samples and fails here;
//  3. an event pass after ONE source changed writes EXACTLY ONE sample,
//     advances ONLY that source's cursor (the mutation "write every
//     cursor" rewrites the untouched ones and fails here) and the delta of
//     the new usage reaches the rollup (skipping the other sources loses
//     no data).
//
// It also pins the NARROWING: the event pass reports ONE source (the
// watcher) and the other three are not even listed — the cursors of the
// untouched sources keep their write time.
func TestEventPathWritesOnlyChangedSources(t *testing.T) {
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("claude-code manifest missing")
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := parse.NewJSONLScan(*m, parse.Thresholds{})
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatal(err)
	}

	// Fixture h2-subagents: 2 root sessions + 2 subagent files = 4 sources.
	src := filepath.Join("..", "..", "testdata", "fixtures", "claude-code", "0.0.0-doc", "h2-subagents")
	slugDir := filepath.Join(t.TempDir(), "p1")
	if err := copiarArbol(src, slugDir); err != nil {
		t.Fatal(err)
	}
	rels, err := jsonlRels(slugDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 4 {
		t.Fatalf("rels = %v, want 4 (h2-subagents: 2 sessions + 2 subagents)", rels)
	}
	// The target of the change is a ROOT session file (the sidechain files
	// are nested; the root one keeps the parent link untouched).
	var targetRel string
	for _, r := range rels {
		if !strings.Contains(r, "/") {
			targetRel = r
			break
		}
	}
	if targetRel == "" {
		t.Fatalf("no root session file in %v", rels)
	}

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "buffer.db"), store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	def := config.Defaults()
	dedup := aggregate.NewDedupStateStore(st, "", def.Aggregate.DedupStateCap, def.Aggregate.DedupStateTotalCap)
	d := &Daemon{
		store: st, key: key, dedup: dedup,
		baselines: map[string]aggregate.Cumulative{},
		host:      "test-host",
		// budget zero: this test isolates the event path, not the §1.5 budget.
	}
	hp := &harnessPipeline{man: m, redactor: redactor, jsonl: scan, installed: true}
	ctx := context.Background()

	count := func(q string) int {
		t.Helper()
		var n int
		if err := st.DB().QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rollupTokens := func() int64 {
		t.Helper()
		var tok int64
		if err := st.DB().QueryRow(`SELECT COALESCE(sum(tokens_in+tokens_out),0) FROM samples_rollup`).Scan(&tok); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	readCursors := func() map[string]cursorRow {
		t.Helper()
		rows, err := st.DB().Query(`SELECT fuente, cursor, updated_at FROM cursors`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]cursorRow{}
		for rows.Next() {
			var f, c string
			var u int64
			if err := rows.Scan(&f, &c, &u); err != nil {
				t.Fatal(err)
			}
			out[f] = cursorRow{cursor: c, updatedAt: u}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1) PERIODIC cycle: one sample per session per cycle (§6.1).
	now := time.Now()
	n, err := d.cicloJSONLTarget(ctx, hp, slugDir, now, false, nil)
	if err != nil {
		t.Fatalf("periodic cycle: %v", err)
	}
	if n != len(rels) {
		t.Fatalf("periodic cycle wrote %d samples, want %d (§6.1: one per session)", n, len(rels))
	}
	samples0 := count(`SELECT count(*) FROM samples`)
	locations0 := count(`SELECT count(*) FROM agent_locations`)
	cursors0 := readCursors()
	if len(cursors0) != len(rels) {
		t.Fatalf("cursors = %d, want %d (one cursor per source, R13a)", len(cursors0), len(rels))
	}
	tokens0 := rollupTokens()
	if tokens0 <= 0 {
		t.Fatalf("rollup without the accumulated usage of the periodic cycle: %d", tokens0)
	}

	// 2) EVENT pass with NO change: nothing is written. The watcher reports
	// ONE source (the event path scans only the reported sources).
	now2 := now.Add(time.Second)
	n, err = d.cicloJSONLTarget(ctx, hp, slugDir, now2, true, []string{targetRel})
	if err != nil {
		t.Fatalf("event cycle (no change): %v", err)
	}
	if n != 0 {
		t.Fatalf("event cycle with no change wrote %d samples, want 0 (only changed sources are emitted)", n)
	}
	if got := count(`SELECT count(*) FROM samples`); got != samples0 {
		t.Fatalf("event cycle with no change wrote %d samples, want %d", got, samples0)
	}
	if got := count(`SELECT count(*) FROM agent_locations`); got != locations0 {
		t.Fatalf("event cycle with no change wrote %d locations, want %d", got, locations0)
	}
	if got := readCursors(); !sameCursors(cursors0, got) {
		t.Fatalf("event cycle with no change rewrote the cursors:\n before %v\n after  %v", cursors0, got)
	}

	// 3) ONE source changes (a complete assistant line with new usage).
	path := filepath.Join(slugDir, filepath.FromSlash(targetRel))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	prefix := ""
	if len(data) > 0 && data[len(data)-1] != '\n' {
		prefix = "\n"
	}
	line := prefix + `{"isSidechain":false,"message":{"content":[{"text":"turno nuevo","type":"text"}],` +
		`"id":"msg_event_01","model":"claude-sonnet-4-5","role":"assistant",` +
		`"usage":{"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"input_tokens":11,"output_tokens":7}},` +
		`"timestamp":"2026-11-20T10:05:00.000Z","type":"assistant","uuid":"u-event-01"}` + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// 4) EVENT pass after the change: EXACTLY ONE sample, ONE cursor moved.
	now3 := now.Add(2 * time.Second)
	n, err = d.cicloJSONLTarget(ctx, hp, slugDir, now3, true, []string{targetRel})
	if err != nil {
		t.Fatalf("event cycle (one change): %v", err)
	}
	if n != 1 {
		t.Fatalf("event cycle with one changed source wrote %d samples, want 1 (only the changed source is emitted)", n)
	}
	if got := count(`SELECT count(*) FROM samples`); got != samples0+1 {
		t.Fatalf("event cycle with one changed source wrote %d samples in total, want %d", got, samples0+1)
	}
	cursors3 := readCursors()
	changed := fuenteSegura(key, filepath.ToSlash(filepath.Base(slugDir))) + "/" + targetRel
	for fuente, before := range cursors0 {
		after, ok := cursors3[fuente]
		if !ok {
			t.Fatalf("cursor of %q disappeared", fuente)
		}
		if fuente == changed {
			if after.cursor == before.cursor {
				t.Fatalf("cursor of the changed source %q did not advance (%q)", fuente, after.cursor)
			}
			if after.updatedAt == before.updatedAt {
				t.Fatalf("cursor of the changed source %q was not rewritten", fuente)
			}
			continue
		}
		if after != before {
			t.Fatalf("cursor of the UNCHANGED source %q was rewritten: before %+v after %+v", fuente, before, after)
		}
	}
	// The delta of the new usage reaches the rollup: skipping the other
	// sources loses no data (11 in + 7 out).
	if got, want := rollupTokens(), tokens0+18; got != want {
		t.Fatalf("rollup tokens = %d, want %d (the delta of the changed source must reach the rollup)", got, want)
	}
}

// cursorRow is the snapshot of one cursor row (value + write time).
type cursorRow struct {
	cursor    string
	updatedAt int64
}

// sameCursors compares two cursor snapshots (value + updated_at).
func sameCursors(a, b map[string]cursorRow) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va != vb {
			return false
		}
	}
	return true
}
