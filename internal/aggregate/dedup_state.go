// Política de cap del estado de dedup de los parsers (H1, §12 paso 4).
//
// Frontera: el parser (jsonl_line_schema) NO persiste (paso 3); produce el
// estado acumulado JSONLSourceState y el AGREGADOR decide cómo persistirlo y
// cómo acotarlo. El daemon le devuelve el estado en la siguiente pasada vía
// JSONLScanOptions.States.
//
// ── DECISIÓN (v1.5, presupuesto §9.4): tres cotas con CONSOLIDACIÓN FIFO ──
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
//   - memoria O(cota) por fuente.
//
// Las tres cotas (config aggregate.*):
//  1. Cap POR FUENTE (default 512, consolidate): evicta la mitad más vieja
//     del frente del FIFO mientras len(Usage) > cap.
//  2. Cap GLOBAL a escala Store (dedup_state_total_cap, default 32768,
//     enforceTotalCap): el cap por fuente deja el total creciendo
//     linealmente con el nº de fuentes (1000 × 257 ≈ 257k entradas ≈
//     decenas de MB — el hallazgo del presupuesto §9.4). Mientras el total
//     exceda el cap se consolida la fuente MENOS RECIENTEMENTE ACTIVA
//     (LastSeenMS menor; empate → alfabético, determinista) hasta su
//     ventana caliente (dedupHotFloor): las fuentes con actividad reciente
//     conservan más detalle; las dormidas, solo el total consolidado. Los
//     totales acumulados NO se pierden: viven en __consolidated__ y, para
//     las deltas, en la última muestra persistida (§6.1/C5) — el estado de
//     dedup NO necesita el histórico completo por fuente, solo las
//     entradas recientes + totales (justificación: sumUsage alimenta los
//     attrs ACUMULADOS de la muestra y las deltas derivan contra la última
//     muestra persistida, no contra el estado).
//  3. RECONSTRUCCIÓN del mapa tras cada consolidación (rebuildUsage): la
//     evicción (delete) NO devuelve la memoria de los buckets de un mapa
//     Go — el array conserva la capacidad histórica (1000 fuentes con
//     buckets de 1000 entradas ≈ 100 MB retenidos para 257 entradas vivas
//     cada una: el factor dominante del residente a escala, medido con
//     heap profile en la auditoría §9.4).
//
// ── Trade-offs documentados (aceptados) ──
//  1. attrs["turns"] = len(st.Usage) del parser: tras consolidar N entradas
//     en 1, `turns` pasa a subcontar en N−1 turnos; con el cap GLOBAL el
//     subconteo es mayor en las fuentes dormidas (hasta turns=1). Es un
//     contador derivado de presentación, no una métrica de facturación —
//     se acepta a cambio de no tocar el parser (frontera del paso 3).
//  2. Si un id YA consolidado reapareciera (solo posible si el mismo
//     message.id llega en una pasada posterior a la consolidación), su
//     valor nuevo se sumaría de nuevo → doble conteo de ESA entrada. En el
//     flujo normal es imposible: append-only + cursor por offset (cada
//     línea se lee una vez); el re-parse completo por archivo reescrito usa
//     resetState (estado fresco, sin consolidación heredada); y un turno
//     repartido entre dos pasadas vive en la COLA del FIFO (los ids
//     tocados en la última pasada se mueven al final del orden, Ingest).
//     La ventana residual exige cap+256 entradas nuevas en UNA pasada —
//     fuera de todo perfil real. El cap GLOBAL aplica el mismo trade-off
//     sobre fuentes dormidas: su turno abierto (si lo hubiera) sería el id
//     de la cola, que la ventana caliente conserva.
//  3. El orden FIFO se mantiene en el AGREGADOR (insertion-order de ids
//     nuevos + ids TOCADOS al final entre pasadas), no en el parser: es el
//     precio de la frontera.
//
// ── Persistencia ──
// El estado vive en <datadir>/parser_state.json (NO en el buffer: el esquema
// §5 es contrato y `CWD` del estado jamás se persiste en claro — §6.2: "viaja
// solo por redact"). El CWD se retiene SOLO en memoria del daemon entre
// pasadas; tras reinicio, la próxima línea con cwd lo restaura (el parser lo
// re-funde con "último valor gana"). CWD omitido del JSON persistido.
//
// El guardado es STREAMING (Save: una fuente por Encode — el árbol jamás se
// materializa en memoria) y el formato se VERSIONA: v2 = claves
// fuente-segura (la MISMA clave que cursors: el estado viaja con su cursor,
// C4). v1 = defecto del paso 4 detectado en la auditoría §9.4 (el estado
// quedó persistido con la clave rel del parser, que NUNCA se reencontraba
// con la clave fuente-segura de State): no es recuperable (rel →
// fuente-segura exige la clave de hash) y se DESCARTA al cargar — el coste
// es una única ventana: para sesiones activas, la próxima pasada parte del
// cursor y los totales que alimentan las deltas viven en la última muestra
// persistida (§6.1/C5). El archivo se reescribe v2 en el próximo Save.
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
// (JSONLSourceState, H1) con caps por fuente y GLOBALES y consolidación FIFO.
type DedupStateStore struct {
	path string
	cap  int
	// totalCap: cap GLOBAL de entradas de usage (todas las fuentes sumadas;
	// 0 = sin cap, solo tests unitarios de una fuente).
	totalCap int
	// entries: total de entradas de usage vivas (invariante mantenida por
	// Ingest/consolidate*/Forget/Load — evita el recompte O(fuentes) en el
	// enforcement del cap global).
	entries int
	// states: fuente-segura (misma clave que cursors.fuente) → estado.
	states map[string]*parse.JSONLSourceState
	// order: fuente → ids en orden de INSERCIÓN (FIFO del cap); los ids
	// TOCADOS en la última pasada van al final (ventana caliente).
	order map[string][]string
	// cwds: CWD en claro SOLO en memoria (jamás persistido, §6.2).
	cwds map[string]string
}

// NewDedupStateStore construye el store de estados. cap ≤ 0 → sin cap por
// fuente y totalCap ≤ 0 → sin cap global (uso en tests unitarios de una
// sola fuente; el daemon siempre pasa los defaults de config: 512 y 32768).
func NewDedupStateStore(path string, cap, totalCap int) *DedupStateStore {
	return &DedupStateStore{
		path:     path,
		cap:      cap,
		totalCap: totalCap,
		states:   map[string]*parse.JSONLSourceState{},
		order:    map[string][]string{},
		cwds:     map[string]string{},
	}
}

// Load carga el estado persistido (best-effort: archivo corrupto → estado
// vacío y warning del caller; la próxima pasada reconstruye los acumulados
// desde el cursor — el "último valor gana" de H1 hace el re-parse seguro).
//
// Versiones del formato (ver el bloque Persistencia del paquete): v2 = keys
// fuente-segura; v1 = legado (claves rel del parser, defecto del paso 4) →
// DESCARTADO al cargar. La primera carga tras la actualización pierde una
// ventana de acumulados en sesiones activas; es un coste único y aceptado —
// el descarte NO es silencioso: Load devuelve descartado=true y el llamador
// (daemon) lo loguea como WARN (§6.2: solo la decisión, jamás contenido).
func (d *DedupStateStore) Load() (descartado bool, err error) {
	b, err := os.ReadFile(d.path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil // primer arranque
		}
		return false, fmt.Errorf("aggregate: leyendo estado de dedup %s: %w", d.path, err)
	}
	var raw struct {
		Version int `json:"version"`
		Sources map[string]struct {
			State persistedJSONLState `json:"state"`
			Order []string            `json:"order"`
		} `json:"sources"`
	}
	if err := unmarshalStrict(b, &raw); err != nil {
		return false, fmt.Errorf("aggregate: estado de dedup %s corrupto (se reconstruye desde los cursores): %w", d.path, err)
	}
	switch raw.Version {
	case 2:
	case 1:
		// Legado: no recuperable (rel → fuente-segura exige la clave de
		// hash) y ya inservible — se descarta; el próximo Save reescribe v2.
		// El sentinel le dice al llamador que lo loguee (WARN): el usuario
		// debe saber que hubo una ventana de acumulados perdida en la
		// primera corrida tras actualizar (se re-derivan del cursor).
		return true, nil
	default:
		return false, fmt.Errorf("aggregate: estado de dedup %s con versión %d desconocida (se reconstruye desde los cursores)", d.path, raw.Version)
	}
	for fuente, src := range raw.Sources {
		d.states[fuente] = src.State.toState()
		d.order[fuente] = src.Order
		d.entries += len(src.State.Usage)
	}
	return false, nil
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
	if _, werr := w.WriteString(`{"version":2,"sources":{`); werr != nil {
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
// gana", H1); aquí se registra el orden de inserción de ids nuevos, los
// ids TOCADOS (valor cambiado en esta pasada) van al final del FIFO (la
// ventana caliente cubre el turno abierto de la última pasada), se aplica
// el cap por fuente con consolidación y el cap GLOBAL a escala Store.
// cwdCache inyecta el CWD recordado en memoria si el estado fusionado no
// lo trae. Las claves de res.States deben ser fuente-seguras (las mismas
// de cursors — el daemon hace el rekey desde la clave rel del parser).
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
		prior := d.states[fuente]
		priorOrden := map[string]struct{}{}
		for _, id := range d.order[fuente] {
			priorOrden[id] = struct{}{}
		}
		var nuevos []string
		for id := range st.Usage {
			if _, ok := priorOrden[id]; !ok {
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
		if prior != nil {
			for id, u := range st.Usage {
				if pu, ok := prior.Usage[id]; ok && pu != u {
					d.removeOrder(fuente, id)
					d.order[fuente] = append(d.order[fuente], id)
				}
			}
		}
		d.states[fuente] = st
		d.entries += len(st.Usage)
		if prior != nil {
			d.entries -= len(prior.Usage)
		}
		if d.cap > 0 {
			d.entries -= d.consolidate(fuente, st)
		}
		// El estado devuelto al parser ya SIN cwd en la copia persistida:
		// el objeto en memoria del ciclo puede conservarlo (viaja solo por
		// redact); la PERSISTENCIA lo omite (fromState).
	}
	d.enforceTotalCap()
}

// consolidate aplica el cap POR FUENTE: mientras len(Usage) > cap, evicta la
// mitad más vieja (frente del FIFO) sumándola en ConsolidatedKey. Si el
// orden no cubre todas las entradas (caso anómalo: state fusionado con ids
// fuera del orden), el remanente se evicta por orden lexicográfico — el cap
// SIEMPRE se cumple y los totales siguen exactos (la consolidación es
// asociativa). Devuelve el nº de entradas evictadas; tras la evicción el
// mapa y el orden se RECONSTRUYEN (rebuildUsage: delete no devuelve los
// buckets).
func (d *DedupStateStore) consolidate(fuente string, st *parse.JSONLSourceState) int {
	antes := len(st.Usage)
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
	if evictadas := antes - len(st.Usage); evictadas > 0 {
		rebuildUsage(st)
		d.order[fuente] = rebuildOrder(d.order[fuente])
		return evictadas
	}
	return 0
}

// consolidateHasta consolida UNA fuente hasta un objetivo EXACTO de
// entradas (una única evicción por el frente del FIFO; los remanentes sin
// orden se evictan por clave). La usa el cap GLOBAL — el cap por fuente
// conserva consolidate y su comportamiento testado. Devuelve las entradas
// evictadas (0 si ya estaba bajo el objetivo).
func (d *DedupStateStore) consolidateHasta(fuente string, st *parse.JSONLSourceState, objetivo int) int {
	antes := len(st.Usage)
	if antes <= objetivo {
		return 0
	}
	var sum parse.JSONLUsage
	if len(d.order[fuente]) > 0 {
		evict := antes - objetivo
		if evict > len(d.order[fuente]) {
			evict = len(d.order[fuente])
		}
		for _, id := range d.order[fuente][:evict] {
			sum = sum.Add(st.Usage[id])
			delete(st.Usage, id)
		}
		d.order[fuente] = d.order[fuente][evict:]
	}
	// Remanente sin orden (anómalo): evict determinista por clave hasta el
	// objetivo (el cap SIEMPRE se cumple; la consolidación es asociativa).
	keys := make([]string, 0, len(st.Usage))
	for id := range st.Usage {
		if id != ConsolidatedKey {
			keys = append(keys, id)
		}
	}
	sort.Strings(keys)
	for _, id := range keys {
		if len(st.Usage) <= objetivo {
			break
		}
		sum = sum.Add(st.Usage[id])
		delete(st.Usage, id)
		d.removeOrder(fuente, id)
	}
	st.Usage[ConsolidatedKey] = st.Usage[ConsolidatedKey].Add(sum)
	rebuildUsage(st)
	d.order[fuente] = rebuildOrder(d.order[fuente])
	return antes - len(st.Usage)
}

// dedupHotFloor: ventana caliente mínima que el cap GLOBAL conserva por
// fuente (los ids MÁS RECIENTES del FIFO). Justificación: las líneas
// llegan en orden de archivo y la pasada se detiene al final de la última
// línea completa — el ÚNICO id que puede reaparecer en la pasada siguiente
// (turno repartido entre pasadas, H1) vive en la cola del orden. 64 cubre
// con holgura turnos muy largos e ids tocados repetidos; bajo presión del
// cap el floor baja a la mitad por barrido (enforceTotalCap) hasta el
// mínimo operativo (2: __consolidated__ + 1 caliente).
const dedupHotFloor = 64

// enforceTotalCap aplica el cap GLOBAL a escala Store (ver la DECISIÓN del
// paquete): mientras el total de entradas exceda totalCap, consolida las
// fuentes menos recientemente activas hasta su ventana caliente. Si todas
// quedan en el floor y el total aún excede, el floor baja a la mitad por
// barrido; en el límite el total queda acotado por el nº de fuentes
// (1 entrada consolidada por fuente). Sin cap (totalCap ≤ 0): no-op.
func (d *DedupStateStore) enforceTotalCap() {
	if d.totalCap <= 0 || d.entries <= d.totalCap {
		return
	}
	for floor := dedupHotFloor; ; floor /= 2 {
		if d.entries <= d.totalCap {
			return
		}
		minimo := max(floor, 2)
		progressed := false
		for _, fuente := range d.fuentesPorActividad() {
			if d.entries <= d.totalCap {
				return
			}
			st := d.states[fuente]
			if len(st.Usage) <= minimo {
				continue
			}
			d.entries -= d.consolidateHasta(fuente, st, minimo)
			progressed = true
		}
		if !progressed || floor <= 2 {
			return
		}
	}
}

// fuentesPorActividad ordena las fuentes por MENOR actividad (LastSeenMS
// asc; empate → alfabético, determinismo entre pasadas).
func (d *DedupStateStore) fuentesPorActividad() []string {
	out := make([]string, 0, len(d.states))
	for fuente := range d.states {
		out = append(out, fuente)
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := d.states[out[i]].LastSeenMS, d.states[out[j]].LastSeenMS
		if li != lj {
			return li < lj
		}
		return out[i] < out[j]
	})
	return out
}

// rebuildUsage RECONSTRUYE el mapa de usage al tamaño real del contenido:
// la evicción (delete) no devuelve la memoria de los buckets — el array de
// buckets conserva la capacidad histórica del mapa (cota 3 de la DECISIÓN
// del paquete: el factor dominante del residente a escala §9.4).
func rebuildUsage(st *parse.JSONLSourceState) {
	uso := make(map[string]parse.JSONLUsage, len(st.Usage))
	for k, v := range st.Usage {
		uso[k] = v
	}
	st.Usage = uso
}

// rebuildOrder recorta el backing array del orden tras un evict por el
// frente (mismo razonamiento que rebuildUsage; los appends posteriores
// reasignan solos cuando el array recortado se agota).
func rebuildOrder(order []string) []string {
	if len(order) == cap(order) || cap(order)-len(order) < len(order)/4 {
		return order
	}
	out := make([]string, len(order))
	copy(out, order)
	return out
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
	if st, ok := d.states[fuente]; ok {
		d.entries -= len(st.Usage)
	}
	delete(d.states, fuente)
	delete(d.order, fuente)
	delete(d.cwds, fuente)
}

// Len informa cuántas fuentes tiene el estado (diagnóstico/doctor).
func (d *DedupStateStore) Len() int { return len(d.states) }

// CapBytesPromedio no aplica: el cap es por ENTRADAS (turnos), no bytes —
// ver config aggregate.dedup_state_cap (por fuente) y
// aggregate.dedup_state_total_cap (global a escala Store).
