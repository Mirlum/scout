package store

// Tests de las lecturas de la CLI (paso 5): LoadCursorStats con SQL agregado
// (count/min/max en una query, sin cargar filas en memoria).

import (
	"context"
	"testing"
)

func TestLoadCursorStatsAgregado(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()

	// Tabla vacía: ceros, sin fuente (0 = sin cursores, §5).
	stats, err := s.LoadCursorStats(ctx)
	if err != nil {
		t.Fatalf("LoadCursorStats vacío: %v", err)
	}
	if stats.Total != 0 || stats.OldestAt != 0 || stats.NewestAt != 0 || stats.StaleSource != "" {
		t.Fatalf("stats de tabla vacía = %+v, want ceros", stats)
	}

	// Tres filas: count/min/max correctos y StaleSource = la más vieja.
	rows := []CursorRow{
		{Fuente: "h1/a.jsonl", Cursor: "10", Inode: "i1", UpdatedAt: 3000},
		{Fuente: "h1/b.jsonl", Cursor: "20", Inode: "i2", UpdatedAt: 1000}, // la más vieja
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
		t.Fatalf("StaleSource=%q, want h1/b.jsonl (cursor más viejo)", stats.StaleSource)
	}
}
