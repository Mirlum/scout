// Package aggregate implementa el agregador local (§6, §12 paso 4):
//
//   - Conversión de ACUMULADOS a DELTAS: los parsers emiten muestras con
//     totales acumulados por sesión (opencode: columnas agregadas de
//     session_v2, R14; claude-code: sumUsage del estado dedup H1). El
//     rollup horario (§5 samples_rollup) necesita el consumo DEL PERIODO:
//     delta(muestra) = cum(muestra) − cum(última muestra persistida del
//     agente) — la MISMA regla que el backfill de compactación aplica sobre
//     el crudo (store.Compact), así ambos caminos producen la misma serie.
//     Un delta negativo (estado reiniciado: transcript reescrito bajo el
//     cursor) se clampa a 0: esos tokens ya fueron contados bajo la serie
//     anterior y no deben re-sumarse.
//   - Umbrales de presupuesto del contrato de estados (§1.5): WARNING por
//     consumo sobre umbral por ventana y CRITICAL por presupuesto agotado,
//     evaluados sobre el consumo POR VENTANA: los deltas de samples_rollup
//     dentro de la ventana + el delta de la muestra en curso (el acumulado
//     de sesión JAMÁS entra — inflaría la ventana con todo el histórico).
//   - Kinds y truncado del sync_outbox (§5, S6a — el truncado mismo vive en
//     store.TruncatePayload).
//   - Política de cap del estado de dedup de los parsers (H1), con la
//     justificación completa en dedup_state.go: consolidación FIFO de las
//     entradas más viejas de usage — los totales acumulados de la sesión
//     viven en las samples, así que consolidar NO pierde métricas.
//
// NUNCA guarda contenido (frontera del paso 3 ya establecida): el agregador
// solo ve muestras del modelo común ya redactadas.
package aggregate

import (
	"encoding/json"
	"fmt"

	"github.com/duvango/mirlum/internal/harness/model"
)

// Cumulative es el acumulado por sesión que interesa al rollup (§5):
// tokens in/out y costo si la fuente lo da (D4: cost 0.0 es dato válido).
type Cumulative struct {
	In, Out int64
	Cost    float64
	HasCost bool
}

// numOfAny extrae un número de un valor de attrs: los attrs VIAJAN por JSON
// (samples.attrs → float64 al releerse, §5) pero en memoria del parser son
// int64 — ambas formas deben producir el MISMO acumulado (la baseline del
// delta es idéntica venga de donde venga).
func numOfAny(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int64:
		return float64(t), true
	case int:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	}
	return 0, false
}

// CumulativeOf extrae el acumulado de una muestra: desglose de attrs
// (tokens_input/tokens_output/cost_usd) y, sin desglose, el total de la
// muestra (§5 rollup: "desglose si la fuente lo provee (attrs); si no,
// total en tokens_in").
func CumulativeOf(s model.Sample) Cumulative {
	c := Cumulative{}
	if v, ok := numOfAny(s.Attrs["tokens_input"]); ok {
		c.In = int64(v)
	}
	if v, ok := numOfAny(s.Attrs["tokens_output"]); ok {
		c.Out = int64(v)
	}
	if v, ok := numOfAny(s.Attrs["cost_usd"]); ok {
		c.Cost = v
		c.HasCost = true
	}
	if c.In == 0 && c.Out == 0 && s.Tokens != nil {
		c.In = *s.Tokens
	}
	return c
}

// Delta es la contribución de una muestra al rollup horario (§5).
type Delta struct {
	AgentID     string
	BucketStart int64 // epoch ms alineado a 1 hora
	TokensIn    int64
	TokensOut   int64
	Cost        float64
	HasCost     bool
	Estado      model.Estado
}

// HourBucket alinea un epoch ms al inicio de su hora (§5 bucket_start).
func HourBucket(ts int64) int64 { return ts - ts%3_600_000 }

// Delta de una muestra contra la base previa del agente (regla §6.1:
// "tokens reconstruidos por diferencia de acumulados"; negativo → 0).
func diff(prev, now Cumulative) (in, out int64, cost float64, hasCost bool) {
	in = max0(now.In - prev.In)
	out = max0(now.Out - prev.Out)
	if now.HasCost {
		cost = maxF(now.Cost - prev.Cost)
		hasCost = true
	}
	return in, out, cost, hasCost
}

func max0(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func maxF(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

// DeltaOf calcula el delta de UNA muestra contra prev (que NO se muta) y
// devuelve el acumulado nuevo para que el caller lo guarde como base.
func DeltaOf(prev Cumulative, s model.Sample) Delta {
	now := CumulativeOf(s)
	in, out, cost, hasCost := diff(prev, now)
	return Delta{
		AgentID:     s.AgentID,
		BucketStart: HourBucket(s.Ts),
		TokensIn:    in,
		TokensOut:   out,
		Cost:        cost,
		HasCost:     hasCost,
		Estado:      s.Estado,
	}
}

// OutboxKind decide el kind del sync_outbox para una muestra (§5: 'sample' |
// 'state_change' | 'drift' | 'warning' | 'critical'). En hito 1 el outbox se
// llena con todo lo push-able: una muestra por fila; el kind refleja el
// estado (los UNKNOWN con motivo de schema son 'drift'; daemon_not_running y
// stale se evalúan EN LECTURA (C1) y jamás se persisten aquí).
func OutboxKind(s model.Sample) string {
	switch {
	case s.Estado == model.EstadoCritical:
		return "critical"
	case s.Estado == model.EstadoWarning:
		return "warning"
	case s.Estado == model.EstadoUnknown:
		switch model.StatusReason(s.Reason) {
		case model.ReasonSchemaDrift, model.ReasonSchemaUnverified:
			return "drift"
		}
		return "sample"
	default:
		return "sample"
	}
}

// Budget son los umbrales de presupuesto del contrato de estados (§1.5,
// config.toml [thresholds]). 0 = desactivado.
type Budget struct {
	WindowMS       int64
	WarningTokens  int64
	CriticalTokens int64
	WarningCost    float64
	CriticalCost   float64
}

// BudgetEval evalúa los umbrales de presupuesto sobre el consumo de la
// VENTANA (tokens = in+out de samples_rollup DENTRO de la ventana + el delta
// de la muestra en curso, que aún no está persistido; costo ídem — el caller
// los pasa ya sumados). El ACUMULADO de sesión JAMÁS entra aquí: inflaría la
// ventana con todo el histórico de una sesión larga y los umbrales §1.5 se
// dispararían sin consumo real por ventana.
// SOLO ELEVA: un UNKNOWN no se degrada ni un CRITICAL por fallo de agente
// (E1, motivo propio) se baja por presupuesto; devuelve ok=false si el
// consumo no excede umbral. El estado sale como model.EstadoConMotivo: un
// WARNING/CRITICAL sin motivo es imposible de construir (§1.5).
func BudgetEval(windowTokens int64, windowCost float64, b Budget) (model.EstadoConMotivo, bool) {
	if b.WindowMS <= 0 {
		return model.EstadoConMotivo{}, false
	}
	if b.CriticalTokens > 0 && windowTokens >= b.CriticalTokens {
		return model.CriticalMotivado("presupuesto_agotado"), true
	}
	if b.WarningTokens > 0 && windowTokens >= b.WarningTokens {
		return model.WarningMotivado("presupuesto_warning"), true
	}
	if b.CriticalCost > 0 && windowCost >= b.CriticalCost {
		return model.CriticalMotivado("presupuesto_agotado"), true
	}
	if b.WarningCost > 0 && windowCost >= b.WarningCost {
		return model.WarningMotivado("presupuesto_warning"), true
	}
	return model.EstadoConMotivo{}, false
}

// attrsJSON serializa los attrs de una muestra para samples.attrs/sync_outbox.
func attrsJSON(s model.Sample) (string, error) {
	if len(s.Attrs) == 0 {
		return "", nil
	}
	b, err := json.Marshal(s.Attrs)
	if err != nil {
		return "", fmt.Errorf("aggregate: attrs no serializables: %w", err)
	}
	return string(b), nil
}
