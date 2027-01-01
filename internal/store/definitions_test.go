package store

// Tests of the definition-discovery persistence (v1.18/paso 2d): the daemon
// persists the discovered occurrences so the readers do NOT scan the filesystem
// per cycle. Full-refresh semantics (deleted occurrences get marked absent),
// idempotent upsert, and the tolerant read for pre-1.6 buffers.

import (
	"context"
	"path/filepath"
	"testing"
)

func TestPersistDefinitionOccurrencesUpsert(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	now := int64(1000)
	occs := []DefinitionOccurrenceRow{
		{Kind: "agent", Name: "reviewer", Path: "/work/managent/.opencode/agent/reviewer.md", Harness: "opencode", Scope: "project", Project: "managent", SourcePath: ".opencode/agent", Fingerprint: "fp1", SizeBytes: 100, MtimeMS: 500, Certainty: "alta", ReadStatus: "ok", FirstSeen: now, LastSeen: now},
		{Kind: "agent", Name: "architect", Path: "/work/ND/.opencode/agent/architect.md", Harness: "opencode", Scope: "declared", Project: "ND", SourcePath: "ND/.opencode/agent", Fingerprint: "fp2", Certainty: "media", ReadStatus: "ok", FirstSeen: now, LastSeen: now},
	}
	if err := s.PersistDefinitionOccurrences(ctx, occs, now); err != nil {
		t.Fatalf("persist: %v", err)
	}
	got, err := s.LoadDefinitionOccurrences(ctx)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("loaded %d occurrences, want 2", len(got))
	}
	byName := map[string]DefinitionOccurrenceRow{}
	for _, r := range got {
		byName[r.Name] = r
	}
	if byName["reviewer"].Project != "managent" || byName["reviewer"].Fingerprint != "fp1" {
		t.Errorf("reviewer = %+v, want project=managent fp1", byName["reviewer"])
	}
	if byName["architect"].Project != "ND" || byName["architect"].Scope != "declared" {
		t.Errorf("architect = %+v, want project=ND scope=declared", byName["architect"])
	}
	// Idempotent: persisting the SAME set again does not duplicate.
	if err := s.PersistDefinitionOccurrences(ctx, occs, now+10); err != nil {
		t.Fatalf("re-persist: %v", err)
	}
	got2, _ := s.LoadDefinitionOccurrences(ctx)
	if len(got2) != 2 {
		t.Fatalf("after re-persist: %d occurrences, want 2 (idempotent)", len(got2))
	}
}

func TestPersistDefinitionOccurrencesFullRefreshMarksAbsent(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	now := int64(1000)
	first := []DefinitionOccurrenceRow{
		{Kind: "agent", Name: "reviewer", Path: "/work/p/.opencode/agent/reviewer.md", Harness: "opencode", Scope: "project", Project: "p", Fingerprint: "fp1", Certainty: "alta", ReadStatus: "ok", FirstSeen: now, LastSeen: now},
		{Kind: "agent", Name: "ghost", Path: "/work/p/.opencode/agent/ghost.md", Harness: "opencode", Scope: "project", Project: "p", Fingerprint: "fp2", Certainty: "alta", ReadStatus: "ok", FirstSeen: now, LastSeen: now},
	}
	if err := s.PersistDefinitionOccurrences(ctx, first, now); err != nil {
		t.Fatal(err)
	}
	// Second scan: ghost.md was DELETED (only reviewer remains).
	second := []DefinitionOccurrenceRow{first[0]}
	second[0].LastSeen = now + 50
	if err := s.PersistDefinitionOccurrences(ctx, second, now+50); err != nil {
		t.Fatal(err)
	}
	got, _ := s.LoadDefinitionOccurrences(ctx)
	if len(got) != 1 || got[0].Name != "reviewer" {
		t.Fatalf("after full refresh: %+v, want only reviewer (ghost marked absent)", got)
	}
	// The deleted occurrence is still in the table but ABSENT (not loaded).
	var absent int64
	if err := s.DB().QueryRow(`SELECT count(*) FROM definition_occurrences WHERE name='ghost' AND absent_since IS NOT NULL`).Scan(&absent); err != nil {
		t.Fatal(err)
	}
	if absent != 1 {
		t.Fatalf("ghost absent_since rows = %d, want 1 (marked absent, not deleted)", absent)
	}
}

func TestLoadDefinitionMoves(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	// Scan 1: reviewer at path A.
	if err := s.PersistDefinitionOccurrences(ctx, []DefinitionOccurrenceRow{
		{Kind: "agent", Name: "reviewer", Path: "/work/p/.opencode/agent/reviewer.md", Harness: "opencode", Scope: "project", Project: "p", Fingerprint: "fp-same", Certainty: "alta", ReadStatus: "ok", FirstSeen: 1, LastSeen: 1},
	}, 1); err != nil {
		t.Fatal(err)
	}
	if moves, _ := s.LoadDefinitionMoves(ctx); len(moves) != 0 {
		t.Fatalf("moves before the move = %d, want 0", len(moves))
	}
	// Scan 2: reviewer MOVED to path B (SAME fingerprint); the old path is gone
	// (full-refresh marked it absent). → A→B is a MOVE.
	if err := s.PersistDefinitionOccurrences(ctx, []DefinitionOccurrenceRow{
		{Kind: "agent", Name: "reviewer", Path: "/work/other/.opencode/agent/reviewer.md", Harness: "opencode", Scope: "project", Project: "other", Fingerprint: "fp-same", Certainty: "alta", ReadStatus: "ok", FirstSeen: 2, LastSeen: 2},
	}, 2); err != nil {
		t.Fatal(err)
	}
	moves, err := s.LoadDefinitionMoves(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 1 {
		t.Fatalf("moves = %d, want 1: %+v", len(moves), moves)
	}
	m := moves[0]
	if m.Name != "reviewer" || m.FromPath != "/work/p/.opencode/agent/reviewer.md" || m.ToPath != "/work/other/.opencode/agent/reviewer.md" {
		t.Errorf("move = %+v, want A→B", m)
	}
}

func TestLoadDefinitionMovesNotADeletionOrVariant(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	// A definition at A (fingerprint F) + one at C (fingerprint G, a DIFFERENT
	// content — a variant, not a move).
	if err := s.PersistDefinitionOccurrences(ctx, []DefinitionOccurrenceRow{
		{Kind: "agent", Name: "reviewer", Path: "/work/p/reviewer.md", Harness: "opencode", Scope: "project", Project: "p", Fingerprint: "F", Certainty: "alta", ReadStatus: "ok", FirstSeen: 1, LastSeen: 1},
		{Kind: "agent", Name: "reviewer", Path: "/work/q/reviewer.md", Harness: "opencode", Scope: "project", Project: "q", Fingerprint: "G", Certainty: "alta", ReadStatus: "ok", FirstSeen: 1, LastSeen: 1},
	}, 1); err != nil {
		t.Fatal(err)
	}
	// Scan 2: the G variant disappears (a DELETION, not a move — no present
	// occurrence carries F at a new path). The F one stays at its path.
	if err := s.PersistDefinitionOccurrences(ctx, []DefinitionOccurrenceRow{
		{Kind: "agent", Name: "reviewer", Path: "/work/p/reviewer.md", Harness: "opencode", Scope: "project", Project: "p", Fingerprint: "F", Certainty: "alta", ReadStatus: "ok", FirstSeen: 2, LastSeen: 2},
	}, 2); err != nil {
		t.Fatal(err)
	}
	moves, err := s.LoadDefinitionMoves(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 0 {
		t.Fatalf("a deletion/variant must NOT be a move, got: %+v", moves)
	}
}

func TestLoadDefinitionMovesTolerantPre16(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	if _, err := s.DB().Exec(`DROP TABLE definition_occurrences`); err != nil {
		t.Fatal(err)
	}
	moves, err := s.LoadDefinitionMoves(ctx)
	if err != nil {
		t.Fatalf("tolerant read errored on a pre-1.6 buffer: %v", err)
	}
	if len(moves) != 0 {
		t.Fatalf("got %d moves on a buffer without the table, want 0", len(moves))
	}
}

func TestLoadDefinitionOccurrencesTolerantPre16(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	// Simulate a pre-1.6 buffer: the table does not exist.
	if _, err := s.DB().Exec(`DROP TABLE definition_occurrences`); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadDefinitionOccurrences(ctx)
	if err != nil {
		t.Fatalf("tolerant read errored on a pre-1.6 buffer: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d occurrences on a buffer without the table, want 0", len(got))
	}
}

func TestPersistDefinitionOccurrencesReadOnly(t *testing.T) {
	// A read-only connection must refuse the write (ErrReadOnly, C2/D5).
	path := filepath.Join(t.TempDir(), "buffer.db")
	w, err := Open(path, ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.PersistDefinitionOccurrences(context.Background(), nil, 1); err != nil {
		t.Fatalf("seed: %v", err)
	}
	w.Close()
	ro, err := Open(path, ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.PersistDefinitionOccurrences(context.Background(), nil, 1); err != ErrReadOnly {
		t.Fatalf("read-only persist err = %v, want ErrReadOnly", err)
	}
}
