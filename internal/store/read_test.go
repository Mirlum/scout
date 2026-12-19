package store

// Tests for CLI reads (step 5): LoadCursorStats with aggregate SQL
// (count/min/max in one query, without loading rows into memory).

import (
	"context"
	"testing"
)

func TestLoadCursorStatsAggregated(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()

	// Empty table: zeros, no source (0 = no cursors, §5).
	stats, err := s.LoadCursorStats(ctx)
	if err != nil {
		t.Fatalf("empty LoadCursorStats: %v", err)
	}
	if stats.Total != 0 || stats.OldestAt != 0 || stats.NewestAt != 0 || stats.StaleSource != "" {
		t.Fatalf("empty table stats = %+v, want zeros", stats)
	}

	// Three rows: correct count/min/max and StaleSource = the oldest.
	rows := []CursorRow{
		{Fuente: "h1/a.jsonl", Cursor: "10", Inode: "i1", UpdatedAt: 3000},
		// The oldest.
		{Fuente: "h1/b.jsonl", Cursor: "20", Inode: "i2", UpdatedAt: 1000},
		{Fuente: "h2/c.db", Cursor: "30", UpdatedAt: 2000},
	}
	for _, r := range rows {
		if _, err := s.DB().Exec(`INSERT INTO cursors (fuente, cursor, inode, updated_at)
			VALUES (?, ?, ?, ?)`, r.Fuente, r.Cursor, r.Inode, r.UpdatedAt); err != nil {
			t.Fatalf("insert cursor: %v", err)
		}
	}
	stats, err = s.LoadCursorStats(ctx)
	if err != nil {
		t.Fatalf("LoadCursorStats: %v", err)
	}
	if stats.Total != 3 {
		t.Fatalf("Total=%d, want 3", stats.Total)
	}
	if stats.OldestAt != 1000 || stats.NewestAt != 3000 {
		t.Fatalf("min/max = %d/%d, want 1000/3000", stats.OldestAt, stats.NewestAt)
	}
	if stats.StaleSource != "h1/b.jsonl" {
		t.Fatalf("StaleSource=%q, want h1/b.jsonl (oldest cursor)", stats.StaleSource)
	}
}
