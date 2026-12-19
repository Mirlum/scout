package daemon

// The in-memory cursor cache (§9.4).
//
// The daemon is the ONLY writer of the `cursors` table (§5, C2: one daemon per
// user; the CLI opens the buffer read-only). The event path needs the cursor
// of the sources that the watcher reported in EVERY cycle: reading them from
// SQL was the biggest CPU cost of the event storm — the statement was
// COMPILED again on every call (the IN list changes with the number of
// sources) and compiling is pure CPU.
//
// The cache is loaded ONCE (one query) and updated with the rows that the
// daemon itself writes, after a successful PersistCycle: if the write fails,
// the transaction is rolled back and the cache is NOT touched (the row in the
// buffer and the row in memory stay the same).

import (
	"context"
	"fmt"

	"github.com/mirlum/scout/internal/store"
)

// cursorRows returns the cursors of the given sources. The cache is loaded
// from the buffer on the first use (one query) and from then on it is read
// from memory. The sources WITHOUT a cursor do NOT appear in the map: the
// caller treats them as "without cursor" (offset 0).
func (d *Daemon) cursorRows(ctx context.Context, fuentes []string) (map[string]store.CursorRow, error) {
	d.cursorMu.Lock()
	defer d.cursorMu.Unlock()
	if d.cursors == nil {
		rows, err := d.store.LoadAllCursors(ctx)
		if err != nil {
			return nil, fmt.Errorf("daemon: loading the cursors: %w", err)
		}
		d.cursors = rows
	}
	out := make(map[string]store.CursorRow, len(fuentes))
	for _, f := range fuentes {
		if row, ok := d.cursors[f]; ok {
			out[f] = row
		}
	}
	return out, nil
}

// putCursors records in the cache the cursor rows that the daemon has just
// written. ONLY after a successful PersistCycle: if the transaction failed,
// the buffer did not change and neither does the cache.
func (d *Daemon) putCursors(rows []store.CursorRow) {
	if len(rows) == 0 {
		return
	}
	d.cursorMu.Lock()
	defer d.cursorMu.Unlock()
	if d.cursors == nil {
		d.cursors = map[string]store.CursorRow{}
	}
	for _, r := range rows {
		d.cursors[r.Fuente] = r
	}
}
