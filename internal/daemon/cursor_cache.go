package daemon

// Caché de cursors en memoria (§9.4).
//
// El daemon es el ÚNICO escritor de la tabla `cursors` (§5, C2: un daemon por
// usuario; la CLI abre el buffer en solo lectura). El event path necesita el
// cursor de las fuentes que el watcher reportó en CADA ciclo: leerlos de SQL
// era el mayor coste de CPU de la tormenta de eventos — la sentencia se
// COMPILABA de nuevo en cada llamada (la lista IN cambia con el número de
// fuentes) y compilar es CPU puro.
//
// La caché se carga UNA vez (una consulta) y se actualiza con las filas que
// el propio daemon escribe, después de un PersistCycle exitoso: si la
// escritura falla, la transacción se deshace y la caché NO se toca (la fila
// en el buffer y la fila en memoria siguen siendo la misma).

import (
	"context"
	"fmt"

	"github.com/mirlum/scout/internal/store"
)

// cursorRows devuelve los cursores de las fuentes dadas. La caché se carga
// del buffer en el primer uso (una consulta) y de ahí en adelante se lee de
// memoria. Las fuentes SIN cursor NO aparecen en el mapa: el llamador las
// trata como "sin cursor" (offset 0).
func (d *Daemon) cursorRows(ctx context.Context, fuentes []string) (map[string]store.CursorRow, error) {
	d.cursorMu.Lock()
	defer d.cursorMu.Unlock()
	if d.cursors == nil {
		rows, err := d.store.LoadAllCursors(ctx)
		if err != nil {
			return nil, fmt.Errorf("daemon: cargando los cursors: %w", err)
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

// putCursors registra en la caché las filas de cursor que el daemon acaba de
// escribir. SOLO tras un PersistCycle exitoso: si la transacción falló, el
// buffer no cambió y la caché tampoco.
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
