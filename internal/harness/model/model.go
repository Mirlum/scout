package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Estado es un estado del contrato de estados del agente (§1.5, v1.2 con C1).
// UNKNOWN es honestidad, no error: nunca se degrada a OK por silencio y viaja
// siempre con su motivo (§1.5 "Reglas del contrato").
type Estado string

const (
	// EstadoOK: la fuente crece (actividad reciente), o hay procesos vivos del
	// harness en reposo legítimo (corroboración por harness, A2).
	EstadoOK Estado = "OK"
	// EstadoWarning: sin crecimiento de la fuente de forma prolongada CON
	// procesos vivos del harness (posible turno atascado), o consumo sobre
	// umbral (tokens/costo por ventana sobre el tope configurado).
	EstadoWarning Estado = "WARNING"
	// EstadoCritical: dos niveles (v1.2, A2) — por-harness (garantizado):
	// ningún proceso vivo del harness con actividad reciente de turno;
	// por-sesión (best-effort, condicionado a cwd, solo con enlace verificado
	// y confidence: measured); o presupuesto agotado (tope consumido).
	EstadoCritical Estado = "CRITICAL"
	// EstadoUnknown: el shape observado no matchea ningún fixture validado
	// (schema_unverified, A1), rotura de formato conocida (schema_drift),
	// fuente ilegible (source_unreadable), daemon caído (daemon_not_running)
	// o última muestra vieja (stale) — los dos últimos se evalúan EN LECTURA
	// (C1).
	EstadoUnknown Estado = "UNKNOWN"
)

// Estados en orden canónico (para docs/doctor); la severidad real está en
// Severity() y MaxEstado().
func Estados() []Estado {
	return []Estado{EstadoOK, EstadoWarning, EstadoCritical, EstadoUnknown}
}

// Valid informa si e es uno de los cuatro estados del contrato (§1.5).
func (e Estado) Valid() bool {
	switch e {
	case EstadoOK, EstadoWarning, EstadoCritical, EstadoUnknown:
		return true
	}
	return false
}

// Severity devuelve la severidad del estado para max_estado del rollup
// (§5, samples_rollup.max_estado): OK < WARNING < CRITICAL; UNKNOWN se cuenta
// aparte (devuelve -1: no compite en la escala de severidad).
func (e Estado) Severity() int {
	switch e {
	case EstadoOK:
		return 0
	case EstadoWarning:
		return 1
	case EstadoCritical:
		return 2
	default:
		return -1 // UNKNOWN y cualquier valor inválido: cuenta aparte
	}
}

// IsUnknown informa si el estado es UNKNOWN.
func (e Estado) IsUnknown() bool { return e == EstadoUnknown }

// MaxEstado calcula la máxima severidad de un conjunto de estados según el
// contrato del rollup horario (§5): OK < WARNING < CRITICAL, con UNKNOWN
// contado APARTE (los UNKNOWN no degradan ni elevan el máximo del bucket).
// Si el conjunto está vacío o solo contiene UNKNOWN, el resultado es OK
// (severidad mínima): la decisión de cómo presentar un bucket 100 % UNKNOWN
// es de presentación (status/doctor), no del agregado.
func MaxEstado(estados []Estado) Estado {
	worst := EstadoOK
	for _, e := range estados {
		if e == EstadoUnknown {
			continue
		}
		if e.Severity() > worst.Severity() {
			worst = e
		}
	}
	return worst
}

// Confidence acompaña a cada muestra (§1.5, ajuste v1.1 #2).
type Confidence string

const (
	// ConfidenceMeasured: valores leídos directamente de la fuente.
	ConfidenceMeasured Confidence = "measured"
	// ConfidenceEstimated: valores derivados (tokens reconstruidos por
	// diferencia de acumulados, costo estimado por pricing, liveness inferida
	// por reconciliación en lugar de evento observado).
	ConfidenceEstimated Confidence = "estimated"
)

// Confidences en orden canónico.
func Confidences() []Confidence {
	return []Confidence{ConfidenceMeasured, ConfidenceEstimated}
}

// Valid informa si c es una confidence del contrato (§1.5).
func (c Confidence) Valid() bool {
	switch c {
	case ConfidenceMeasured, ConfidenceEstimated:
		return true
	}
	return false
}

// StatusReason es el motivo del estado. Los cinco motivos de UNKNOWN (§1.5)
// están tipados; los estados OK/WARNING/CRITICAL llevan motivos libres pero
// SIEMPRE no vacíos ("el estado sin motivo no es una muestra válida", §1.5).
type StatusReason string

const (
	// ReasonSchemaUnverified (A1): el shape observado no matchea ningún
	// fixture validado (decisión por hash del schema observado).
	ReasonSchemaUnverified StatusReason = "schema_unverified"
	// ReasonSchemaDrift: rotura de formato conocida — hash desconocido con
	// tasa de líneas no reconocidas sobre umbral (§9.5).
	ReasonSchemaDrift StatusReason = "schema_drift"
	// ReasonSourceUnreadable: la fuente es ilegible (permisos, BD corrupta o
	// bloqueada, archivo truncado, -wal/-shm inaccesibles — D2).
	ReasonSourceUnreadable StatusReason = "source_unreadable"
	// ReasonDaemonNotRunning (C1): el lock del daemon está huérfano o el PID
	// está muerto — se evalúa EN LECTURA (status/doctor), nunca es estado
	// persistido de una muestra.
	ReasonDaemonNotRunning StatusReason = "daemon_not_running"
	// ReasonStale (C1): la última muestra supera stale_after (config) — se
	// evalúa EN LECTURA, la historia en samples no se reescribe.
	ReasonStale StatusReason = "stale"
)

// UnknownReasons en orden canónico (§1.5).
func UnknownReasons() []StatusReason {
	return []StatusReason{
		ReasonSchemaUnverified, ReasonSchemaDrift, ReasonSourceUnreadable,
		ReasonDaemonNotRunning, ReasonStale,
	}
}

// ---------------------------------------------------------------- EstadoConMotivo

// EstadoConMotivo es el par (estado, motivo) INSEPARABLE del contrato §1.5.
// Es la forma SANCIONADA de producir un estado: los campos no exportados
// fuerzan a pasar por los constructors, y un estado no-OK SIN motivo es
// IMPOSIBLE DE CONSTRUIR (en compilación, no en runtime):
//
//   - UNKNOWN solo sale de UnknownMotivado, que EXIGE un StatusReason tipado
//     (uno de los cinco de §1.5): omitir el argumento no compila; pasar ""
//     exige un cast explícito — evasión, no omisión — y el constructor la
//     rechaza con panic (error de programación, como un índice fuera de
//     rango).
//   - OK/WARNING/CRITICAL salen de OKMotivado/WarningMotivado/
//     CriticalMotivado, que EXIGEN pasar un motivo (omisión no compila);
//     el motivo es libre (p. ej. "agent_turn_failed", motivo propio E1 de
//     opencode) pero NO vacío (panics ante evasión) y nunca puede ser uno
//     de los motivos tipados de UNKNOWN (§1.5: son honestidad del
//     observador, no diagnóstico de régimen del agente).
//
// Sample (la representación plana de persistencia/JSON) conserva sus campos
// para el escaneo de la BD; Validate SIGUE siendo la barrera en los límites
// de E/S (BD, outbox). La invariante del contrato se garantiza AQUÍ, en el
// punto donde el estado SE DECIDE.
type EstadoConMotivo struct {
	estado Estado
	motivo string
}

// Estado devuelve el estado del par.
func (p EstadoConMotivo) Estado() Estado { return p.estado }

// Motivo devuelve el motivo del par (SIEMPRE no vacío, §1.5).
func (p EstadoConMotivo) Motivo() string { return p.motivo }

// motivoLibre valida un motivo libre (OK/WARNING/CRITICAL): no vacío y jamás
// uno de los motivos tipados de UNKNOWN. Panic = evasión explícita, no dato.
func motivoLibre(estado Estado, motivo string) string {
	if strings.TrimSpace(motivo) == "" {
		panic(fmt.Sprintf("model: estado %s SIN motivo — el estado sin motivo no es una muestra válida (§1.5): el constructor exige un motivo no vacío", estado))
	}
	if StatusReason(motivo).IsUnknownReason() {
		panic(fmt.Sprintf("model: motivo %q de UNKNOWN en estado %s — los motivos UNKNOWN pertenecen SOLO a UNKNOWN (§1.5, C1)", motivo, estado))
	}
	return motivo
}

// OKMotivado construye un estado OK con su motivo libre (no vacío).
func OKMotivado(motivo string) EstadoConMotivo {
	return EstadoConMotivo{estado: EstadoOK, motivo: motivoLibre(EstadoOK, motivo)}
}

// WarningMotivado construye un estado WARNING con su motivo libre (no vacío).
func WarningMotivado(motivo string) EstadoConMotivo {
	return EstadoConMotivo{estado: EstadoWarning, motivo: motivoLibre(EstadoWarning, motivo)}
}

// CriticalMotivado construye un estado CRITICAL con su motivo libre
// (no vacío; p. ej. "agent_turn_failed", motivo propio E1 de opencode).
func CriticalMotivado(motivo string) EstadoConMotivo {
	return EstadoConMotivo{estado: EstadoCritical, motivo: motivoLibre(EstadoCritical, motivo)}
}

// UnknownMotivado construye un estado UNKNOWN con uno de los CINCO
// StatusReason tipados de §1.5 (omisión no compila; un cast con "" o con un
// valor fuera de la lista PANICA: evasión, no omisión).
func UnknownMotivado(r StatusReason) EstadoConMotivo {
	if !r.IsUnknownReason() {
		panic(fmt.Sprintf("model: UNKNOWN con motivo %q no válido: los motivos son %v (§1.5)", string(r), UnknownReasons()))
	}
	return EstadoConMotivo{estado: EstadoUnknown, motivo: string(r)}
}

// EstadoConMotivoPersistido reconstruye el par desde datos PERSISTIDOS (BD,
// outbox) — la frontera externa: los valores no los decide este proceso, así
// que un par inválido (estado sin motivo, UNKNOWN con motivo libre, motivo
// UNKNOWN en estado de régimen) devuelve ERROR y el caller degrada con
// honestidad (C1: nunca se presenta un estado sin motivo).
func EstadoConMotivoPersistido(estado, motivo string) (EstadoConMotivo, error) {
	e := Estado(estado)
	if !e.Valid() {
		return EstadoConMotivo{}, fmt.Errorf("estado %q fuera del contrato (§1.5): %v", estado, Estados())
	}
	if strings.TrimSpace(motivo) == "" {
		return EstadoConMotivo{}, fmt.Errorf("estado %s persistido SIN motivo (§1.5: el estado sin motivo no es una muestra válida)", estado)
	}
	if e == EstadoUnknown && !StatusReason(motivo).IsUnknownReason() {
		return EstadoConMotivo{}, fmt.Errorf("UNKNOWN persistido con motivo %q no válido: los motivos son %v (§1.5)", motivo, UnknownReasons())
	}
	if e != EstadoUnknown && StatusReason(motivo).IsUnknownReason() {
		return EstadoConMotivo{}, fmt.Errorf("motivo %q de UNKNOWN persistido en estado %s (§1.5, C1)", motivo, e)
	}
	return EstadoConMotivo{estado: e, motivo: motivo}, nil
}

// ConSecundaria compone el motivo de PRESENTACIÓN (unificación de caminos,
// C1): un motivo GLOBAL de lectura (daemon_not_running/stale) anula la
// confianza de la muestra pero NO borra la causa específica persistida (A1) —
// se preserva como SECUNDARIA en "primary + secondary". Solo tiene sentido
// sobre UNKNOWN (panic si no: error de programación); una secundaria vacía o
// igual a la primaria no compone nada.
func (p EstadoConMotivo) ConSecundaria(secundaria StatusReason) EstadoConMotivo {
	if p.estado != EstadoUnknown {
		panic(fmt.Sprintf("model: ConSecundaria sobre estado %s — la composición solo aplica a UNKNOWN (C1)", p.estado))
	}
	if secundaria == "" || secundaria == StatusReason(p.motivo) {
		return p
	}
	return EstadoConMotivo{estado: p.estado, motivo: p.motivo + " + " + string(secundaria)}
}

// Aplicar es la forma SANCIONADA de poblar Estado/Reason de una muestra a
// partir del par tipado (la invariante viaja completa hacia la persistencia).
func (s *Sample) Aplicar(p EstadoConMotivo) {
	s.Estado, s.Reason = p.estado, p.motivo
}

// IsUnknownReason informa si r es uno de los cinco motivos de UNKNOWN (§1.5).
func (r StatusReason) IsUnknownReason() bool {
	switch r {
	case ReasonSchemaUnverified, ReasonSchemaDrift, ReasonSourceUnreadable,
		ReasonDaemonNotRunning, ReasonStale:
		return true
	}
	return false
}

// AttrsBytesMax es el tope del JSON de attrs por muestra (§5, samples.attrs,
// límite S6a): "JSON SOLO-MÉTRICAS (allowlist; ≤ 8 KB)".
const AttrsBytesMax = 8 * 1024

// Sample es una muestra del contrato (§1.5, §5): el corazón del hito 1. Es el
// modelo que parse → redact → aggregate producen y que store persiste.
type Sample struct {
	AgentID    string         `json:"agent_id"`         // '<harness>:<fuente-segura>:<id-nativo>' (C4: sin rutas en claro)
	Ts         int64          `json:"ts"`               // epoch ms
	Model      string         `json:"model,omitempty"`  // nombre del modelo (allowlist)
	Tokens     *int64         `json:"tokens,omitempty"` // tokens del periodo (in+out; desglose en attrs si existe)
	Estado     Estado         `json:"estado"`           // 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN' (§1.5)
	Confidence Confidence     `json:"confidence"`       // 'measured' | 'estimated' (§1.5) — NOT NULL en samples
	Reason     string         `json:"reason"`           // motivo del estado (§1.5: nunca vacío; UNKNOWN usa StatusReason)
	Attrs      map[string]any `json:"attrs,omitempty"`  // JSON solo-métricas (≤ 8 KB): status_reason, cost_usd, conteo de tools… Nada de contenido.
}

// Validate aplica el contrato de estados (§1.5) sobre la muestra:
//   - estado y confidence válidos;
//   - motivo SIEMPRE presente ("el estado sin motivo no es una muestra
//     válida");
//   - UNKNOWN exige uno de los cinco StatusReason tipados;
//   - los motivos UNKNOWN pertenecen SOLO a UNKNOWN (nunca a
//     OK/WARNING/CRITICAL: son honestidad, no diagnóstico de régimen);
//   - attrs dentro del tope de 8 KB (S6a, §5).
func (s Sample) Validate() error {
	if s.AgentID == "" {
		return fmt.Errorf("muestra sin agent_id (C4: '<harness>:<fuente-segura>:<id-nativo>')")
	}
	if !s.Estado.Valid() {
		return fmt.Errorf("estado %q fuera del contrato (§1.5): %v", string(s.Estado), Estados())
	}
	if !s.Confidence.Valid() {
		return fmt.Errorf("confidence %q fuera del contrato (§1.5): %v", string(s.Confidence), Confidences())
	}
	if strings.TrimSpace(s.Reason) == "" {
		return fmt.Errorf("el estado sin motivo no es una muestra válida (§1.5)")
	}
	if s.Estado == EstadoUnknown && !StatusReason(s.Reason).IsUnknownReason() {
		return fmt.Errorf("UNKNOWN con motivo %q no válido: los motivos son %v (§1.5)", s.Reason, UnknownReasons())
	}
	if s.Estado != EstadoUnknown && StatusReason(s.Reason).IsUnknownReason() {
		return fmt.Errorf("motivo %q de UNKNOWN en estado %s: los motivos UNKNOWN pertenecen solo a UNKNOWN (§1.5, C1)", s.Reason, s.Estado)
	}
	if len(s.Attrs) > 0 {
		if err := ValidateAttrs(s.Attrs); err != nil {
			return err
		}
	}
	return nil
}

// ValidateAttrs verifica el tope del JSON de attrs (≤ 8 KB, §5/S6a).
func ValidateAttrs(attrs map[string]any) error {
	b, err := json.Marshal(attrs)
	if err != nil {
		return fmt.Errorf("attrs no serializables a JSON: %w", err)
	}
	if len(b) > AttrsBytesMax {
		return fmt.Errorf("attrs exceden %d bytes (%d): límite S6a, §5", AttrsBytesMax, len(b))
	}
	return nil
}
