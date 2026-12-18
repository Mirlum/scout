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
//     (last_seen menor; empate → alfabético, determinista) hasta su ventana
//     caliente (dedupHotFloor): las fuentes con actividad reciente
//     conservan más detalle; las dormidas, solo el total consolidado. Los
//     totales acumulados NO se pierden: viven en __consolidated__ y, para
//     las deltas, en la última muestra persistida (§6.1/C5) — el estado de
//     dedup NO necesita el histórico completo por fuente, solo las
//     entradas recientes + totales (justificación: sumUsage alimenta los
//     attrs ACUMULADOS de la muestra y las deltas derivan contra la última
//     muestra persistida, no contra el estado).
//  3. RECONSTRUCCIÓN del mapa tras cada consolidación (rebuildUsage): la
//     evicción (delete) NO devuelve la memoria de los buckets de un mapa
//     Go — el array conserva la capacidad histórica.
//
// ── ALMACÉN: SQLite POR FILAS (Encargo re-acotado 5, §5 v1.5) ──
// El estado vive en el PROPIO buffer: dedup_sources (fila-meta por fuente)
// + dedup_state (UNA fila por (fuente, message.id) con su ord FIFO) — ya no
// el documento JSON parser_state.json. LOCAL-ONLY (como agent_locations):
// fuera del contrato de sync, sin CWD en claro (§6.2). La POLÍTICA (caps,
// FIFO, __consolidated__, cap global) NO cambia: cambia el almacén.
//
//   - Escritura INCREMENTAL por lote: la dif de la pasada contra el estado
//     previo — upserts de ids nuevos/cambiados + deletes de evictados.
//     JAMÁS se materializa el árbol completo (hereda la garantía del Save
//     streaming que reemplaza: el lote es ≤ cap entradas por fuente y va
//     en UNA transacción por Ingest — un target del ciclo).
//   - Carga por DEMANDA: el arranque NO carga nada (el doc JSON cargaba el
//     árbol completo); State(fuente) hace el SELECT solo cuando el ciclo
//     toca la fuente — O(estado activo), no O(histórico). La memoria deja
//     de depender del marshal/desmarshal del documento completo y el cap
//     global la re-acota igual que antes (fuentes dormidas consolidadas a
//     su ventana caliente; el detalle dormido vive SOLO en las filas).
//   - Retención (§6.1): las fuentes sin toque por agent_idle_days se podan
//     al Compact (store.PruneDedupStale) — su acumulado ya vive en samples.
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
// ── Durabilidad ──
// Los CURSORES viven en el buffer EN LA MISMA transacción que las muestras
// (store.PersistCycle — evidencia con test en Encargo re-acotado 5, punto 1).
// El estado de dedup se escribe POR LOTES dentro del ciclo (un Ingest = un
// target = una tx, DESPUÉS del commit de muestras/cursor): la ventana entre
// el commit de muestras y el lote de dedup es SEGURA por idempotencia —
// re-leer el offset del cursor con un estado anterior reproduce los mismos
// acumulados ("último valor gana" H1) y el delta contra la última muestra
// persistida es 0; el doble conteo es imposible porque lo que gobierna el
// re-leer es el cursor, jamás el estado. Antes la ventana era TODO el ciclo
// (un Save al final); el lote por target la acota a UN target. Un fallo de
// la tx del lote deja el prior en cola (flush conserva): la dif se rehace
// contra el estado que SÍ está en el SQL (la tx es atómica — nada quedó a
// mitad), jamás contra una memoria adelantada.
package aggregate

import (
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/store"
)

// ConsolidatedKey es la entrada sintética donde se suman las entradas
// evictadas (la suma total de la sesión queda EXACTA, ver arriba).
const ConsolidatedKey = "__consolidated__"

// DedupStateStore gestiona el estado de dedup persistido por fuente
// (JSONLSourceState, H1) con caps por fuente y GLOBALES y consolidación FIFO.
// El almacén es el buffer SQLite POR FILAS (§5 v1.5); la política no cambia.
type DedupStateStore struct {
	// s: el buffer (único escritor del ciclo). El estado es interno del
	// paso 4: status/doctor/export jamás lo leen.
	s      *store.Store
	legacy string // <datadir>/parser_state.json legado (migración en Load)
	cap    int
	// totalCap: cap GLOBAL de entradas de usage (todas las fuentes sumadas;
	// 0 = sin cap, solo tests unitarios de una fuente).
	totalCap int
	// entries: total de entradas de usage de las fuentes EN CACHE
	// (invariante mantenida por Ingest/consolidate*/Forget/cargar — evita el
	// recompte O(fuentes) por fuente; el total REAL para el cap global lo
	// da el SQL tras el flush, ver enforceTotalCap).
	entries int
	// states: fuente-segura (misma clave que cursors.fuente) → estado.
	// CACHE del almacén: solo fuentes tocadas/cargadas; la fuente dormida
	// vive SOLO en las filas de SQLite (carga por demanda).
	states map[string]*parse.JSONLSourceState
	// loaded: fuentes cuya cache se sincronizó ya con el almacén (cargada
	// del SQL o ingresada por Ingest) — la dif exige un prior fiel.
	loaded map[string]bool
	// order: fuente → ids en orden de INSERCIÓN (FIFO del cap); los ids
	// TOCADOS en la última pasada van al final (ventana caliente).
	order map[string][]string
	// nextOrd: fuente → siguiente ord (secuencia FIFO por fuente, §5).
	nextOrd map[string]int64
	// updatedAt: fuente → epoch ms del último toque por Ingest (la
	// consolidación NO refresca el toque: no altera el orden de actividad
	// del cap global).
	updatedAt map[string]int64
	// cwds: CWD en claro SOLO en memoria (jamás persistido, §6.2).
	cwds map[string]string
	// pendingPrior: fuente → estado previo a la dif pendiente de escribir
	// (el punto de referencia del SQL tras el último flush exitoso; se
	// CONSERVA si el flush falla — la dif se rehace contra el SQL real).
	pendingPrior map[string]*parse.JSONLSourceState
	// directLots: lotes SIN dif (consolidaciones a la carga) pendientes.
	directLots []store.DedupLot
	// lastErr: primer error de escritura/carga (best-effort fail-open, el
	// estado se reconstruye desde el cursor); Save lo devuelve al ciclo.
	lastErr error
}

// NewDedupStateStore construye el store de estados sobre el buffer SQLite.
// legacyPath es el <datadir>/parser_state.json legado (migración en Load;
// vacío = sin legado). cap ≤ 0 → sin cap por fuente y totalCap ≤ 0 → sin
// cap global (uso en tests unitarios de una sola fuente; el daemon siempre
// pasa los defaults de config: 512 y 32768).
func NewDedupStateStore(s *store.Store, legacyPath string, cap, totalCap int) *DedupStateStore {
	return &DedupStateStore{
		s:            s,
		legacy:       legacyPath,
		cap:          cap,
		totalCap:     totalCap,
		states:       map[string]*parse.JSONLSourceState{},
		loaded:       map[string]bool{},
		order:        map[string][]string{},
		nextOrd:      map[string]int64{},
		updatedAt:    map[string]int64{},
		cwds:         map[string]string{},
		pendingPrior: map[string]*parse.JSONLSourceState{},
	}
}

// Load migra el estado legado parser_state.json a las filas del buffer
// (Encargo re-acotado 5): el arranque YA NO carga el árbol en memoria — la
// carga es por demanda (State). ELECCIÓN DOCUMENTADA: el archivo se RETIRA
// en la misma migración exitosa (borrado), sin fallback de lectura — el
// formato legado está completo y la migración es atómica (una tx del
// buffer), así que un fallback solo conservaría un archivo huérfano que
// podría re-importarse DOS veces. Solo se CONSERVA si la migración falla
// (corrupto/SQL): devolverá error en cada arranque hasta resolverse (el
// estado se reconstruye desde los cursores, igual que antes).
//
// descartado=true: el legado era v1 (claves rel del parser, defecto del
// paso 4 — no recuperable: rel → fuente-segura exige la clave de hash) →
// nada que importar; el archivo se retira igualmente y el llamador loguea
// el WARN.
func (d *DedupStateStore) Load() (descartado bool, err error) {
	if d.s == nil || d.legacy == "" {
		return false, nil
	}
	b, err := os.ReadFile(d.legacy)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil // sin legado (o ya migrado y retirado)
		}
		return false, fmt.Errorf("aggregate: leyendo estado de dedup %s: %w", d.legacy, err)
	}
	var raw struct {
		Version int `json:"version"`
		Sources map[string]struct {
			State persistedJSONLState `json:"state"`
			Order []string            `json:"order"`
		} `json:"sources"`
	}
	if err := unmarshalStrict(b, &raw); err != nil {
		// Se CONSERVA el archivo: el fallo se reporta en cada arranque; el
		// estado se reconstruye desde los cursores (el "último valor gana"
		// de H1 hace el re-parse seguro).
		return false, fmt.Errorf("aggregate: estado de dedup %s corrupto (se reconstruye desde los cursores): %w", d.legacy, err)
	}
	switch raw.Version {
	case 2:
	case 1:
		// Legado inservible (claves rel): retirar el archivo y avisar.
		if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
			return true, fmt.Errorf("aggregate: retirando estado de dedup v1 %s: %w", d.legacy, rmErr)
		}
		return true, nil
	default:
		if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
			return false, fmt.Errorf("aggregate: retirando estado de dedup %s con versión %d desconocida: %w", d.legacy, raw.Version, rmErr)
		}
		return false, fmt.Errorf("aggregate: estado de dedup %s con versión %d desconocida (se reconstruye desde los cursores)", d.legacy, raw.Version)
	}
	// El archivo legado puede quedar huérfano si una migración previa ya
	// importó sus datos (el borrado falló): dedup_sources poblado → retirar
	// SIN re-importar (desde v1.5 el buffer es la única verdad).
	if n, cerr := d.s.CountDedupSources(context.Background()); cerr == nil && n > 0 {
		if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
			return false, fmt.Errorf("aggregate: retirando estado de dedup ya migrado %s: %w", d.legacy, rmErr)
		}
		return false, nil
	}
	// Migración ATÓMICA: TODAS las fuentes del JSON en UNA tx del buffer
	// (sin perder entradas de estado a mitad — req del encargo).
	now := time.Now().UnixMilli()
	lots := make([]store.DedupLot, 0, len(raw.Sources))
	for fuente, src := range raw.Sources {
		st := src.State.toState()
		upserts, nextOrd := rowsDeImport(st, src.Order)
		lots = append(lots, store.DedupLot{
			Meta: store.DedupSourceRow{
				Fuente: fuente, FirstSeenMS: st.FirstSeenMS, LastSeenMS: st.LastSeenMS,
				LastTimestamp: st.LastTimestamp, Model: st.Model, Version: st.Version,
				SessionID: st.SessionID, SpawnedAgents: spawnedDe(st),
				ToolCalls: int64(st.ToolCalls), NextOrd: nextOrd, UpdatedAt: now,
			},
			Upserts: upserts,
		})
	}
	if err := d.s.ImportDedupSources(lots); err != nil {
		// El archivo se conserva: la próxima corrida reintenta (el import es
		// una tx atómica — nada quedó a mitad).
		return false, fmt.Errorf("aggregate: migrando el estado de dedup %s al buffer: %w", d.legacy, err)
	}
	if rmErr := os.Remove(d.legacy); rmErr != nil && !os.IsNotExist(rmErr) {
		// La migración YA importó (tx atómica): el archivo residual se
		// retira en el próximo arranque (Load detecta dedup_sources poblado).
		return false, fmt.Errorf("aggregate: retirando el estado de dedup migrado %s: %w", d.legacy, rmErr)
	}
	return false, nil
}

// State devuelve el estado persistido de una fuente (para los opts del
// parser) y el CWD recordado. Carga POR DEMANDA desde las filas del buffer
// (O(estado activo)): la primera vez que el ciclo toca la fuente; luego
// sirve de cache. Error de SQL → fail-open (estado nil: el parser lo
// reconstruye desde el cursor — el "último valor gana" de H1, mismo
// comportamiento que el JSON corrupto); el error queda en lastErr.
func (d *DedupStateStore) State(fuente string) (*parse.JSONLSourceState, string) {
	if st, ok := d.states[fuente]; ok {
		return st, d.cwds[fuente]
	}
	if !d.loaded[fuente] {
		d.cargar(fuente)
	}
	return d.states[fuente], d.cwds[fuente]
}

// cargar trae UNA fuente del almacén a la cache (meta + filas ordenadas por
// ord = el FIFO reconstruido). El CWD jamás viaja (§6.2): tras reinicio lo
// restaura la próxima línea con cwd (el parser lo re-funde, "último valor
// gana").
func (d *DedupStateStore) cargar(fuente string) {
	d.loaded[fuente] = true
	meta, rows, ok, err := d.s.LoadDedupSource(fuente)
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: cargando el estado de dedup de la fuente: %w", err)
		}
		return // fail-open: sin estado → reconstrucción desde el cursor
	}
	if !ok {
		return // primera pasada: nada persistido
	}
	st := &parse.JSONLSourceState{
		Fuente: fuente, Usage: map[string]parse.JSONLUsage{},
		FirstSeenMS: meta.FirstSeenMS, LastSeenMS: meta.LastSeenMS,
		LastTimestamp: meta.LastTimestamp, Model: meta.Model,
		Version: meta.Version, SessionID: meta.SessionID,
		SpawnedAgents: map[string]struct{}{}, ToolCalls: int(meta.ToolCalls),
	}
	for _, a := range meta.SpawnedAgents {
		st.SpawnedAgents[a] = struct{}{}
	}
	orden := make([]string, 0, len(rows))
	for _, r := range rows {
		st.Usage[r.ID] = parse.JSONLUsage{
			InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
			CacheReadTokens: r.CacheRead, CacheCreationTokens: r.CacheCreation,
		}
		orden = append(orden, r.ID)
	}
	// El orden reconstruido del SELECT (ord ASC) debe estar EN LA CACHE antes
	// de re-acotar: consolidate evicta por el FRENTE del FIFO y reconstruye
	// d.order; asignarlo después dejaría en el orden ids ya evictados.
	d.order[fuente] = orden
	if d.cap > 0 && len(st.Usage) > d.cap {
		// Defensa en profundidad (una fuente legado/dañada puede exceder el
		// cap): re-acotar ANTES de exponerla (totales exactos) y encolar el
		// lote de la consolidación (el SQL no se entera sin él).
		//
		// La secuencia FIFO parte del next_ord PERSISTIDO (meta.NextOrd):
		// Load no rellena d.nextOrd, así que el lote de la consolidación
		// recibe meta.NextOrd (no un mapa vacío) y lo adelanta en su Meta:
		// el consolidado nace al FINAL del FIFO con ord=next_ord, no en
		// ord=0 reutilizando los ords existentes.
		evictados := d.consolidate(fuente, st)
		lote := lotDeConsolidacion(fuente, st, evictados, meta)
		d.directLots = append(d.directLots, lote)
		meta.NextOrd = lote.Meta.NextOrd
	}
	d.states[fuente] = st
	d.nextOrd[fuente] = meta.NextOrd
	d.updatedAt[fuente] = meta.UpdatedAt
	d.entries += len(st.Usage)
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
//
// La escritura al almacén es POR LOTES dentro del ciclo (un Ingest = un
// target): ver el bloque Durabilidad del paquete.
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
		// Invariante de la dif: el prior debe ser fiel al persistido.
		if !d.loaded[fuente] {
			d.cargar(fuente)
		}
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
			antes := len(st.Usage)
			d.consolidate(fuente, st) // los deletes los calcula la dif del flush
			// El neto NO es len(evictados): la entrada consolidada se
			// suma (744 evictados → 257 vivas = −743).
			d.entries -= antes - len(st.Usage)
		}
		if _, pendiente := d.pendingPrior[fuente]; !pendiente {
			// Punto de referencia de la dif: el estado previo a ESTA
			// pasada. Si ya había una dif pendiente (flush fallido), se
			// CONSERVA la más vieja: es la que coincide con el SQL (la tx
			// es atómica — nada quedó a mitad).
			d.pendingPrior[fuente] = prior
		}
		// El estado devuelto al parser queda SIN cwd en el almacén: el
		// objeto en memoria del ciclo puede conservarlo (viaja solo por
		// redact); el ALMACÉN lo omite (metaDeEstado).
	}
	// El cap global SOLO corre cuando el flush escribió algo: el conteo de
	// filas es una consulta sobre la tabla COMPLETA (millones de filas a
	// escala §9.4) y repetirla en cada ciclo sin cambios era el coste
	// dominante del daemon bajo una tormenta de eventos (4.5 ciclos/s ×
	// un COUNT de 2 M de filas). Sin cambios, el total no cambió: el cap
	// sigue como quedó tras el último enforcement.
	hadPending := len(d.pendingPrior) > 0 || len(d.directLots) > 0
	if err := d.flush(); err != nil {
		// flush fallido: la dif queda en cola (prior conservado) y el cap
		// global NO corre este Ingest (corre con el SQL en paz — la memoria
		// sigue acotada por el cap por fuente; el global se re-aplica en el
		// próximo Ingest exitoso).
		return
	}
	if !hadPending {
		return
	}
	d.enforceTotalCap()
	if err := d.flush(); err != nil {
		_ = err // consolidaciones del cap global en cola; lastErr ya lo dice
	}
}

// flush escribe al almacén las difs pendientes (upserts de ids
// nuevos/cambiados con su ord de la secuencia FIFO, deletes de evictados y
// la fila-meta con next_ord) y los lotes directos (consolidaciones a la
// carga). UNA transacción por llamada (un lote del ciclo). El CWD jamás
// viaja (§6.2). En error, las difs quedan en cola (el prior conservado es
// el que coincide con el SQL — ver Ingest).
func (d *DedupStateStore) flush() error {
	if len(d.pendingPrior) == 0 && len(d.directLots) == 0 {
		return d.lastErr
	}
	now := time.Now().UnixMilli()
	lotes := d.directLots
	d.directLots = nil
	for fuente, prior := range d.pendingPrior {
		st := d.states[fuente]
		if st == nil {
			continue // Forget durante el ciclo: el borrado ya se ejecutó
		}
		// Upserts: ids del FIFO (nuevos o con valor cambiado — último valor
		// gana, H1). El ord se asigna en la POSICIÓN real del FIFO (los
		// nuevos/tocados están al final del orden; los intactos conservan
		// el ord persistido — su posición relativa no cambió). Sin prior
		// (primera pasada): TODO el estado es upsert.
		ord := d.nextOrd[fuente]
		var upserts []store.DedupUsageRow
		for _, id := range d.order[fuente] {
			u, ok := st.Usage[id]
			if !ok {
				continue // evictado/reset: su fila va en deletes, no aquí
			}
			if prior != nil {
				if pu, ok := prior.Usage[id]; ok && pu == u {
					continue // sin cambio: la fila ya está (dif incremental)
				}
			}
			upserts = append(upserts, store.DedupUsageRow{
				Fuente: fuente, ID: id,
				InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
				CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
				Ord: ord,
			})
			ord++
		}
		// Remanente sin orden (anómalo): asignar ord determinista al final.
		var sueltos []string
		for id := range st.Usage {
			if !contiene(d.order[fuente], id) {
				sueltos = append(sueltos, id)
			}
		}
		sort.Strings(sueltos)
		for _, id := range sueltos {
			u := st.Usage[id]
			upserts = append(upserts, store.DedupUsageRow{
				Fuente: fuente, ID: id,
				InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
				CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
				Ord: ord,
			})
			ord++
			d.order[fuente] = append(d.order[fuente], id)
		}
		d.nextOrd[fuente] = ord
		// Deletes: ids del prior que ya no están (evictados del cap /
		// reset del estado — H1). Borrar una fila inexistente es inerte.
		var deletes []string
		if prior != nil {
			for id := range prior.Usage {
				if _, ok := st.Usage[id]; !ok {
					deletes = append(deletes, id)
				}
			}
			sort.Strings(deletes)
		}
		lotes = append(lotes, store.DedupLot{
			Meta:    metaDeEstado(fuente, st, d.nextOrd[fuente], now),
			Upserts: upserts,
			Deletes: deletes,
		})
		d.updatedAt[fuente] = now
	}
	if err := d.s.WriteDedupSources(lotes); err != nil {
		// Difs en cola: el prior conservado sigue siendo el del SQL.
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: escribiendo el estado de dedup por filas: %w", err)
		}
		return err
	}
	for fuente := range d.pendingPrior {
		delete(d.pendingPrior, fuente)
	}
	return d.lastErr
}

// enforceTotalCap aplica el cap GLOBAL a escala Store (ver la DECISIÓN del
// paquete): mientras el total de filas del almacén exceda totalCap,
// consolida las fuentes menos recientemente activas hasta su ventana
// caliente. Si todas quedan en el floor y el total aún excede, el floor
// baja a la mitad por barrido; en el límite el total queda acotado por el
// nº de fuentes (1 entrada consolidada por fuente). Sin cap (totalCap ≤ 0):
// no-op. El total viene del SQL (verdad tras el flush); las fuentes EN
// CACHE se consolidan en memoria + lote (flush), las SOLO-EN-SQL por SQL
// (su propia tx — la consolidación es idempotente: un crash la deja sobre
// el cap y el próximo Ingest la re-aplica).
func (d *DedupStateStore) enforceTotalCap() {
	if d.totalCap <= 0 {
		return
	}
	ctx := context.Background()
	total, err := d.s.CountDedupRows(ctx)
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: conteo del cap global de dedup: %w", err)
		}
		return
	}
	if total <= int64(d.totalCap) {
		return
	}
	stats, err := d.s.DedupSourcesByActivity(ctx)
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: fuentes del cap global de dedup: %w", err)
		}
		return
	}
	for floor := dedupHotFloor; ; floor /= 2 {
		if total <= int64(d.totalCap) {
			return
		}
		minimo := max(floor, 2)
		progressed := false
		for _, stat := range stats {
			if total <= int64(d.totalCap) {
				return
			}
			if int(stat.Rows) <= minimo {
				continue
			}
			if st, ok := d.states[stat.Fuente]; ok {
				// EN CACHE: consolidar en memoria y escribir el lote (el
				// flush lo lleva en la MISMA tx del resto de consolidaciones
				// de este barrido). La cache se queda (el orden de actividad
				// la vuelve a necesitar en el próximo ciclo).
				antes := len(st.Usage)
				evictados := d.consolidateHasta(stat.Fuente, st, minimo)
				if len(evictados) > 0 {
					neto := antes - len(st.Usage)
					d.entries -= neto
					total -= int64(neto)
					d.directLots = append(d.directLots, lotDeConsolidacion(
						stat.Fuente, st, evictados, metaDeConsolidacion(d, stat.Fuente, st)))
					progressed = true
				}
				continue
			}
			// SOLO en el SQL (fuente dormida no cargada): consolidación por
			// SQL — el detalle dormido nunca sube a memoria.
			ev, cerr := d.s.ConsolidateDedupSource(ctx, stat.Fuente, minimo)
			if cerr != nil {
				if d.lastErr == nil {
					d.lastErr = fmt.Errorf("aggregate: consolidando fuente dormida del cap global: %w", cerr)
				}
				return
			}
			if ev > 0 {
				total -= int64(ev)
				progressed = true
			}
		}
		if !progressed || floor <= 2 {
			return
		}
	}
}

// Forget elimina el estado de una fuente (cursor reiniciado / fuente
// eliminada): su acumulado ya vive en las samples persistidas. Descarta
// también los lotes de consolidación que `cargar` encoló para la fuente: si
// el file-id cambia en el MISMO ciclo, el flush siguiente escribiría el
// __consolidated__ del archivo VIEJO + su meta en la misma tx que la dif
// fresca; como prior == nil no habría deletes y el acumulado viejo
// sobreviviría en el archivo nuevo. Filtrar aquí (antes del DELETE) es lo
// más simple: no añade una tx extra y deja el almacén como si la fuente
// jamás se hubiera encolado.
func (d *DedupStateStore) Forget(fuente string) {
	if st, ok := d.states[fuente]; ok {
		d.entries -= len(st.Usage)
	}
	delete(d.states, fuente)
	delete(d.loaded, fuente)
	delete(d.order, fuente)
	delete(d.nextOrd, fuente)
	delete(d.updatedAt, fuente)
	delete(d.pendingPrior, fuente)
	delete(d.cwds, fuente)
	if len(d.directLots) > 0 {
		quedan := d.directLots[:0]
		for _, lote := range d.directLots {
			if lote.Meta.Fuente != fuente {
				quedan = append(quedan, lote)
			}
		}
		d.directLots = quedan
	}
	if d.s != nil {
		if err := d.s.DeleteDedupSource(fuente); err != nil && d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: olvidando la fuente del almacén de dedup: %w", err)
		}
	}
}

// Len informa cuántas fuentes tiene el almacén (diagnóstico/doctor):
// las del SQL — la verdad completa, no solo la cache.
func (d *DedupStateStore) Len() int {
	n, err := d.s.CountDedupSources(context.Background())
	if err != nil {
		if d.lastErr == nil {
			d.lastErr = fmt.Errorf("aggregate: conteo de fuentes de dedup: %w", err)
		}
		return len(d.states)
	}
	return n
}

// Save persiste el estado pendiente (las difs quedan escritas por lote en
// cada Ingest; aquí solo el residual — p. ej. una consolidación a la carga
// tras un flush fallido) y devuelve el primer error acumulado del ciclo.
// El nombre se conserva por compatibilidad del pipeline (el Save streaming
// del JSON que reemplaza ya no materializa nada: no hay árbol que serializar).
func (d *DedupStateStore) Save() error {
	if err := d.flush(); err != nil {
		return err
	}
	err := d.lastErr
	d.lastErr = nil
	return err
}

// ---------------------------------------------------------------------------
// Consolidación FIFO (los caps) — la política EXACTA de v1.5, solo que ahora
// cada evicción devuelve los ids para el lote de escritura incremental.

// consolidate aplica el cap POR FUENTE: mientras len(Usage) > cap, evicta la
// mitad más vieja (frente del FIFO) sumándola en ConsolidatedKey. Si el
// orden no cubre todas las entradas (caso anómalo: state fusionado con ids
// fuera del orden), el remanente se evicta por orden lexicográfico — el cap
// SIEMPRE se cumple y los totales siguen exactos (la consolidación es
// asociativa). Devuelve los ids evictados (para el lote de escritura); tras
// la evicción el mapa y el orden se RECONSTRUYEN (rebuildUsage: delete no
// devuelve los buckets).
func (d *DedupStateStore) consolidate(fuente string, st *parse.JSONLSourceState) []string {
	antes := len(st.Usage)
	var evictados []string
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
			ids := d.order[fuente][:evict]
			for _, id := range ids {
				sum = sum.Add(st.Usage[id])
				delete(st.Usage, id)
				evictados = append(evictados, id)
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
				evictados = append(evictados, id)
				d.removeOrder(fuente, id)
			}
		}
		st.Usage[ConsolidatedKey] = st.Usage[ConsolidatedKey].Add(sum)
	}
	if evictadas := antes - len(st.Usage); evictadas > 0 {
		rebuildUsage(st)
		d.order[fuente] = rebuildOrder(d.order[fuente])
		return evictados
	}
	return nil
}

// consolidateHasta consolida UNA fuente hasta un objetivo EXACTO de
// entradas (una única evicción por el frente del FIFO; los remanentes sin
// orden se evictan por clave). La usa el cap GLOBAL — el cap por fuente
// conserva consolidate y su comportamiento testado. Devuelve los ids
// evictados (0-elementos si ya estaba bajo el objetivo).
func (d *DedupStateStore) consolidateHasta(fuente string, st *parse.JSONLSourceState, objetivo int) []string {
	antes := len(st.Usage)
	if antes <= objetivo {
		return nil
	}
	var evictados []string
	var sum parse.JSONLUsage
	if len(d.order[fuente]) > 0 {
		evict := antes - objetivo
		if evict > len(d.order[fuente]) {
			evict = len(d.order[fuente])
		}
		ids := d.order[fuente][:evict]
		for _, id := range ids {
			sum = sum.Add(st.Usage[id])
			delete(st.Usage, id)
			evictados = append(evictados, id)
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
		evictados = append(evictados, id)
		d.removeOrder(fuente, id)
	}
	st.Usage[ConsolidatedKey] = st.Usage[ConsolidatedKey].Add(sum)
	rebuildUsage(st)
	d.order[fuente] = rebuildOrder(d.order[fuente])
	return evictados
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

// ---------------------------------------------------------------------------
// Conversión estado ↔ filas del almacén (§5 v1.5). El CWD JAMÁS viaja (§6.2).

// metaDeEstado construye la fila-meta de una fuente TOCADA (updated_at
// fresco — es un toque real del ciclo).
func metaDeEstado(fuente string, st *parse.JSONLSourceState, nextOrd, now int64) store.DedupSourceRow {
	return store.DedupSourceRow{
		Fuente: fuente, FirstSeenMS: st.FirstSeenMS, LastSeenMS: st.LastSeenMS,
		LastTimestamp: st.LastTimestamp, Model: st.Model, Version: st.Version,
		SessionID: st.SessionID, SpawnedAgents: spawnedDe(st),
		ToolCalls: int64(st.ToolCalls), NextOrd: nextOrd, UpdatedAt: now,
	}
}

// metaDeConsolidacion construye la fila-meta de una CONSOLIDACIÓN (la
// fuente NO fue tocada por el ciclo: updated_at se CONSERVA — la
// consolidación no altera el orden de actividad del cap global).
func metaDeConsolidacion(d *DedupStateStore, fuente string, st *parse.JSONLSourceState) store.DedupSourceRow {
	return store.DedupSourceRow{
		Fuente: fuente, FirstSeenMS: st.FirstSeenMS, LastSeenMS: st.LastSeenMS,
		LastTimestamp: st.LastTimestamp, Model: st.Model, Version: st.Version,
		SessionID: st.SessionID, SpawnedAgents: spawnedDe(st),
		ToolCalls: int64(st.ToolCalls), NextOrd: d.nextOrd[fuente],
		UpdatedAt: d.updatedAt[fuente],
	}
}

// lotDeConsolidacion construye el lote SIN dif de una consolidación:
// deletes de los ids evictados + upsert del consolidado con un ord FRESH
// (sale al final del FIFO, igual que el camino en memoria: tocado va a la
// cola) + meta con next_ord adelantado.
func lotDeConsolidacion(fuente string, st *parse.JSONLSourceState, evictados []string, meta store.DedupSourceRow) store.DedupLot {
	ord := meta.NextOrd
	meta.NextOrd = ord + 1
	var upserts []store.DedupUsageRow
	if u, ok := st.Usage[ConsolidatedKey]; ok {
		upserts = append(upserts, store.DedupUsageRow{
			Fuente: fuente, ID: ConsolidatedKey,
			InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
			Ord: ord,
		})
	}
	return store.DedupLot{Meta: meta, Upserts: upserts, Deletes: evictados}
}

// spawnedDe lista los agentIds sembrados (ordenados, determinista).
func spawnedDe(st *parse.JSONLSourceState) []string {
	if len(st.SpawnedAgents) == 0 {
		return nil
	}
	out := make([]string, 0, len(st.SpawnedAgents))
	for a := range st.SpawnedAgents {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// rowsDeImport convierte un estado del JSON legado en filas del almacén:
// el ord sale del orden FIFO persistido; los remanentes sin orden van al
// final (alfabético, determinista). Devuelve también el next_ord resultante.
func rowsDeImport(st *parse.JSONLSourceState, orden []string) ([]store.DedupUsageRow, int64) {
	vistos := map[string]bool{}
	var out []store.DedupUsageRow
	var ord int64
	filaDe := func(id string) store.DedupUsageRow {
		u := st.Usage[id]
		return store.DedupUsageRow{
			Fuente: st.Fuente, ID: id,
			InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheRead: u.CacheReadTokens, CacheCreation: u.CacheCreationTokens,
			Ord: ord,
		}
	}
	for _, id := range orden {
		if _, ok := st.Usage[id]; !ok {
			continue // id del orden sin fila (JSON dañado a medias): inerte
		}
		out = append(out, filaDe(id))
		vistos[id] = true
		ord++
	}
	var sueltos []string
	for id := range st.Usage {
		if !vistos[id] {
			sueltos = append(sueltos, id)
		}
	}
	sort.Strings(sueltos)
	for _, id := range sueltos {
		out = append(out, filaDe(id))
		ord++
	}
	return out, ord
}

func contiene(list []string, id string) bool {
	for _, k := range list {
		if k == id {
			return true
		}
	}
	return false
}

// CapBytesPromedio no aplica: el cap es por ENTRADAS (turnos), no bytes —
// ver config aggregate.dedup_state_cap (por fuente) y
// aggregate.dedup_state_total_cap (global a escala Store).
