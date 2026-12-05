// Política de cap del estado de dedup de los parsers (H1, §12 paso 4).
//
// Frontera: el parser (jsonl_line_schema) NO persiste (paso 3); produce el
// estado acumulado JSONLSourceState y el AGREGADOR decide cómo persistirlo y
// cómo acotarlo. El daemon le devuelve el estado en la siguiente pasada vía
// JSONLScanOptions.States.
//
// ── DECISIÓN: cap por fuente con CONSOLIDACIÓN FIFO de las entradas más
//
//	viejas de `Usage` (dedup por message.id) ──
//
// Por qué no LRU puro: una entrada evitada y olvidada haría que la siguiente
// aparición de ese message.id (si la hubiera) se contara de nuevo — y, sobre
// todo, ACHICARÍA los totales acumulados que el parser reconstruye con
// sumUsage (los attrs tokens_input/output de la muestra son ACUMULADOS de la
// sesión, H5: el resume REABRE el mismo archivo y puede abarcar días).
// Perder el valor de una entrada vieja = series que retroceden = deltas
// negativos clamped = tokens del periodo jamás contados.
//
// La consolidación evita AMBOS problemas sin tocar el parser: las entradas
// más viejas se SUMAN en una única entrada sintética ("__consolidated__").
// sumUsage no cambia (la suma es asociativa), así que:
//   - los totales acumulados de la sesión quedan EXACTOS;
//   - el dedup de los ids RECIENTES sigue intacto (nunca se evicta el extremo
//     caliente: el cap evicta por el frente FIFO);
//   - memoria O(cap) por fuente (default 512 entradas; el caso adversarial
//     de 1000 sesiones con miles de turnos queda acotado).
//
// Trade-off documentado (aceptado):
//  1. attrs["turns"] = len(st.Usage) del parser: tras consolidar N entradas
//     en 1, `turns` pasa a subcontar en N−1 turnos. Es un contador derivado
//     de presentación, no una métrica de facturación — se acepta a cambio
//     de no tocar el parser (frontera del paso 3).
//  2. Si un id YA consolidado reapareciera (solo posible si el mismo
//     message.id llega en una pasada posterior a la consolidación), su
//     valor nuevo se sumaría de nuevo → doble conteo de ESA entrada. En el
//     flujo normal es imposible: append-only + cursor por offset (cada
//     línea se lee una vez); el re-parse completo por archivo reescrito usa
//     resetState (estado fresco, sin consolidación heredada). La ventana
//     residual exige cap+256 entradas nuevas en UNA pasada — fuera de todo
//     perfil real.
//  3. El orden FIFO se mantiene en el AGREGADOR (insertion-order de ids
//     nuevos entre pasadas), no en el parser: es el precio de la frontera.
//
// ── Persistencia ──
// El estado vive en <datadir>/parser_state.json (NO en el buffer: el esquema
// §5 es contrato y `CWD` del estado jamás se persiste en claro — §6.2: "viaja
// solo por redact"). El CWD se retiene SOLO en memoria del daemon entre
// pasadas; tras reinicio, la próxima línea con cwd lo restaura (el parser lo
// re-funde con "último valor gana"). CWD omitido del JSON persistido.
//
// Consistencia cursor/estado: los CURSORES viven en el buffer (§5) y el
// estado en el archivo — la desincronización ante crash es SEGURA por
// idempotencia: re-leer el mismo offset con un estado anterior reproduce los
// mismos acumulados ("último valor gana" H1) y el delta contra la última
// muestra persistida es 0.
package aggregate

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"agentwatch/internal/harness/parse"
)

// ConsolidatedKey es la entrada sintética donde se suman las entradas
// evictadas (la suma total de la sesión queda EXACTA, ver arriba).
const ConsolidatedKey = "__consolidated__"

// DedupStateStore gestiona el estado de dedup persistido por fuente
// (JSONLSourceState, H1) con cap y consolidación FIFO.
type DedupStateStore struct {
	path string
	cap  int
	// states: fuente-segura (misma clave que cursors.fuente) → estado.
	states map[string]*parse.JSONLSourceState
	// order: fuente → ids en orden de INSERCIÓN (FIFO del cap).
	order map[string][]string
	// cwds: CWD en claro SOLO en memoria (jamás persistido, §6.2).
	cwds map[string]string
}

// NewDedupStateStore construye el store de estados. cap ≤ 0 → sin cap (uso
// en tests unitarios de una sola fuente; el daemon siempre pasa el default
// de config: 512).
func NewDedupStateStore(path string, cap int) *DedupStateStore {
	return &DedupStateStore{
		path:   path,
		cap:    cap,
		states: map[string]*parse.JSONLSourceState{},
		order:  map[string][]string{},
		cwds:   map[string]string{},
	}
}

// Load carga el estado persistido (best-effort: archivo corrupto → estado
// vacío y warning del caller; la próxima pasada reconstruye los acumulados
// desde el cursor — el "último valor gana" de H1 hace el re-parse seguro).
func (d *DedupStateStore) Load() error {
	b, err := os.ReadFile(d.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // primer arranque
		}
		return fmt.Errorf("aggregate: leyendo estado de dedup %s: %w", d.path, err)
	}
	var raw struct {
		Version int `json:"version"`
		Sources map[string]struct {
			State persistedJSONLState `json:"state"`
			Order []string            `json:"order"`
		} `json:"sources"`
	}
	if err := unmarshalStrict(b, &raw); err != nil {
		return fmt.Errorf("aggregate: estado de dedup %s corrupto (se reconstruye desde los cursores): %w", d.path, err)
	}
	for fuente, src := range raw.Sources {
		d.states[fuente] = src.State.toState()
		d.order[fuente] = src.Order
	}
	return nil
}

// Save persiste el estado atómicamente (tmp + rename). SIN CWD (§6.2).
//
// ── STREAMING (v1.5, presupuesto §9.4) ──
// El árbol completo JAMÁS se materializa en memoria: el marshalIndent
// anterior serializaba TODO el estado (a escala §9.4: 1000 fuentes × 257
// entradas ≈ decenas de MB de JSON) en un único bytes.Buffer — el pico de
// RSS del one-shot además de las copias de fromState del árbol entero.
// Aquí las fuentes se escriben UNA A UNA sobre un writer buffered hacia el
// archivo temporal: la memoria acotada es UNA fuente (≤ cap entradas).
//
// Formato: misma shape v1 que el marshalIndent anterior (version, sources,
// {state, order}); encoding/json ordena las claves de mapa, así que las
// fuentes se emiten ordenadas como antes — el único cambio es el
// whitespace (compacto, una fuente por línea, igualmente válido para
// unmarshalStrict). El archivo del formato anterior se lee SIN migración.
func (d *DedupStateStore) Save() error {
	if d.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(d.path), 0o700); err != nil {
		return fmt.Errorf("aggregate: creando datadir del estado: %w", err)
	}
	tmp := d.path + ".tmp"
	if err := d.saveStreaming(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, d.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("aggregate: renombrando estado de dedup: %w", err)
	}
	return nil
}

// saveStreaming escribe el estado completo en tmp por streaming (una fuente
// por Encode — ver Save).
func (d *DedupStateStore) saveStreaming(tmp string) error {
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("aggregate: abriendo estado temporal: %w", err)
	}
	defer f.Close() // cierre tolerado: el error real lo captura el Close explícito
	w := bufio.NewWriterSize(f, 256<<10)
	if _, werr := w.WriteString(`{"version":1,"sources":{`); werr != nil {
		return fmt.Errorf("aggregate: escribiendo estado de dedup: %w", werr)
	}
	// Determinismo: las fuentes en el MISMO orden que el marshalIndent
	// anterior (claves de mapa ordenadas por encoding/json).
	fuentes := make([]string, 0, len(d.states))
	for fuente := range d.states {
		fuentes = append(fuentes, fuente)
	}
	sort.Strings(fuentes)
	enc := json.NewEncoder(w)
	for i, fuente := range fuentes {
		if i > 0 {
			if _, werr := w.WriteString(","); werr != nil {
				return fmt.Errorf("aggregate: escribiendo estado de dedup: %w", werr)
			}
		}
		key, merr := json.Marshal(fuente)
		if merr != nil {
			return fmt.Errorf("aggregate: serializando estado de dedup: %w", merr)
		}
		if _, werr := w.Write(key); werr != nil {
			return fmt.Errorf("aggregate: escribiendo estado de dedup: %w", werr)
		}
		if _, werr := w.WriteString(":"); werr != nil {
			return fmt.Errorf("aggregate: escribiendo estado de dedup: %w", werr)
		}
		raw := struct {
			State persistedJSONLState `json:"state"`
			Order []string            `json:"order"`
		}{State: fromState(d.states[fuente]), Order: d.order[fuente]}
		// Encode añade '\n': una fuente por línea (legible a ojo, JSON
		// válido); el encoder es compacto por defecto.
		if eerr := enc.Encode(raw); eerr != nil {
			return fmt.Errorf("aggregate: serializando estado de dedup: %w", eerr)
		}
	}
	if _, werr := w.WriteString("}}\n"); werr != nil {
		return fmt.Errorf("aggregate: escribiendo estado de dedup: %w", werr)
	}
	if ferr := w.Flush(); ferr != nil {
		return fmt.Errorf("aggregate: escribiendo estado de dedup: %w", ferr)
	}
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("aggregate: cerrando estado de dedup: %w", cerr)
	}
	return nil
}

// Ingest absorbe el resultado de una pasada del parser JSONL: el estado
// devuelto ya viene fusionado con el previo por el parser ("último valor
// gana", H1); aquí se registra el orden de inserción de ids nuevos y se
// aplica el cap con consolidación. cwdCache inyecta el CWD recordado en
// memoria si el estado fusionado no lo trae.
func (d *DedupStateStore) Ingest(res *parse.JSONLScanResult, cwdCache func(fuente string) string) {
	if res == nil {
		return
	}
	for fuente, st := range res.States {
		if st == nil {
			continue
		}
		if st.CWD == "" && cwdCache != nil {
			if cwd := cwdCache(fuente); cwd != "" {
				st.CWD = cwd
			}
		}
		if st.CWD != "" {
			d.cwds[fuente] = st.CWD
		}
		// Orden de inserción: ids presentes ahora y no antes = nuevos.
		prior := map[string]struct{}{}
		for _, id := range d.order[fuente] {
			prior[id] = struct{}{}
		}
		var nuevos []string
		for id := range st.Usage {
			if _, ok := prior[id]; !ok {
				nuevos = append(nuevos, id)
			}
		}
		// Determinismo: el orden de llegada real no es observable desde
		// fuera del parser; el orden alfabético de los NUEVOS ids es
		// estable entre pasadas (cualquier orden de evicción conserva los
		// totales EXACTOS por la consolidación — la FIFO es una heurística
		// de "más viejo primero").
		sort.Strings(nuevos)
		d.order[fuente] = append(d.order[fuente], nuevos...)
		d.states[fuente] = st
		if d.cap > 0 {
			d.consolidate(fuente, st)
		}
		// El estado devuelto al parser ya SIN cwd en la copia persistida:
		// el objeto en memoria del ciclo puede conservarlo (viaja solo por
		// redact); la PERSISTENCIA lo omite (fromState).
	}
}

// consolidate aplica el cap: mientras len(Usage) > cap, evicta la mitad más
// vieja (frente del FIFO) sumándola en ConsolidatedKey. Si el orden no cubre
// todas las entradas (caso anómalo: state fusionado con ids fuera del
// orden), el remanente se evicta por orden lexicográfico — el cap SIEMPRE se
// cumple y los totales siguen exactos (la consolidación es asociativa).
func (d *DedupStateStore) consolidate(fuente string, st *parse.JSONLSourceState) {
	for len(st.Usage) > d.cap {
		evict := len(st.Usage) - d.cap/2
		if evict > len(d.order[fuente]) {
			evict = len(d.order[fuente])
		}
		if evict <= 0 && len(d.order[fuente]) > 0 {
			break
		}
		var sum parse.JSONLUsage
		if len(d.order[fuente]) > 0 {
			evicted := d.order[fuente][:evict]
			for _, id := range evicted {
				sum = sum.Add(st.Usage[id])
				delete(st.Usage, id)
			}
			d.order[fuente] = d.order[fuente][evict:]
		} else {
			// Remanente sin orden (anómalo): evict determinista por clave.
			keys := make([]string, 0, len(st.Usage))
			for id := range st.Usage {
				if id != ConsolidatedKey {
					keys = append(keys, id)
				}
			}
			sort.Strings(keys)
			for _, id := range keys {
				if len(st.Usage) <= d.cap {
					break
				}
				sum = sum.Add(st.Usage[id])
				delete(st.Usage, id)
				d.removeOrder(fuente, id)
			}
		}
		st.Usage[ConsolidatedKey] = st.Usage[ConsolidatedKey].Add(sum)
	}
}

// removeOrder elimina un id del orden (fallback sin orden).
func (d *DedupStateStore) removeOrder(fuente, id string) {
	list := d.order[fuente]
	for i, k := range list {
		if k == id {
			d.order[fuente] = append(list[:i:i], list[i+1:]...)
			return
		}
	}
}

// State devuelve el estado persistido de una fuente (para los opts del
// parser) y el CWD recordado.
func (d *DedupStateStore) State(fuente string) (*parse.JSONLSourceState, string) {
	st := d.states[fuente]
	return st, d.cwds[fuente]
}

// Forget elimina el estado de una fuente (cursor reiniciado / fuente
// eliminada): su acumulado ya vive en las samples persistidas.
func (d *DedupStateStore) Forget(fuente string) {
	delete(d.states, fuente)
	delete(d.order, fuente)
	delete(d.cwds, fuente)
}

// Len informa cuántas fuentes tiene el estado (diagnóstico/doctor).
func (d *DedupStateStore) Len() int { return len(d.states) }

// CapBytesPromedio no aplica: el cap es por ENTRADAS (turnos), no bytes —
// ver config aggregate.dedup_state_cap.
