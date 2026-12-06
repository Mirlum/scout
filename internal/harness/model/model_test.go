package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Golden test del contrato de estados (§12 paso 1): fija los valores literales
// que viajan al buffer (samples.estado, samples.confidence) y al JSON de attrs
// (status_reason). Si un golden falla, el cambio es un cambio de CONTRATO
// (§1.5): debe hacerse a conciencia y regenerando el golden con
// AGENTWATCH_GOLDEN_UPDATE=1.
//
// Regenerar: AGENTWATCH_GOLDEN_UPDATE=1 go test ./internal/harness/model/

func TestContratoGolden(t *testing.T) {
	contrato := map[string]any{
		"estados":         Estados(),
		"confidences":     Confidences(),
		"unknown_reasons": UnknownReasons(),
		"severidad":       "OK(0) < WARNING(1) < CRITICAL(2); UNKNOWN(-1) se cuenta aparte (max_estado, §5)",
		"attrs_bytes_max": AttrsBytesMax,
		"severities": map[string]int{
			string(EstadoOK):       EstadoOK.Severity(),
			string(EstadoWarning):  EstadoWarning.Severity(),
			string(EstadoCritical): EstadoCritical.Severity(),
			string(EstadoUnknown):  EstadoUnknown.Severity(),
		},
		"sample_ejemplo": Sample{
			AgentID:    "claude-code:<fuente-segura>:<id-nativo>",
			Ts:         1764806400000,
			Model:      "claude-sonnet-4-5",
			Estado:     EstadoOK,
			Confidence: ConfidenceMeasured,
			Reason:     "fuente_activa",
			Attrs:      map[string]any{"tool_calls": map[string]int{"read": 3}},
		},
	}
	got, err := json.MarshalIndent(contrato, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')

	goldenPath := filepath.Join("testdata", "contrato.golden.json")
	if os.Getenv("AGENTWATCH_GOLDEN_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("golden del contrato ausente (regenéralo con AGENTWATCH_GOLDEN_UPDATE=1): %v", err)
	}
	if string(want) != string(got) {
		t.Fatalf("contrato de estados cambió respecto del golden %s (§1.5):\n--- want ---\n%s\n--- got ---\n%s",
			goldenPath, want, got)
	}
}

func TestValidate(t *testing.T) {
	ok := func(s Sample) bool {
		err := s.Validate()
		return err == nil
	}

	// Muestra válida completa.
	valid := Sample{
		AgentID:    "claude-code:h1/ses.jsonl:abc",
		Ts:         1764806400000,
		Model:      "m",
		Estado:     EstadoOK,
		Confidence: ConfidenceMeasured,
		Reason:     "fuente_activa",
	}
	if !ok(valid) {
		t.Fatalf("muestra válida rechazada: %v", valid.Validate())
	}

	// Estado sin motivo: no es una muestra válida (§1.5).
	sinMotivo := valid
	sinMotivo.Reason = ""
	if err := sinMotivo.Validate(); err == nil {
		t.Fatal("muestra sin motivo aceptada (§1.5: el estado sin motivo no es válida)")
	}

	// UNKNOWN exige motivo tipado de la lista de §1.5.
	u := Sample{AgentID: "a", Ts: 1, Estado: EstadoUnknown, Confidence: ConfidenceMeasured, Reason: "fuente_activa"}
	if err := u.Validate(); err == nil {
		t.Fatal("UNKNOWN con motivo libre aceptado")
	}
	for _, r := range UnknownReasons() {
		u.Reason = string(r)
		if err := u.Validate(); err != nil {
			t.Fatalf("UNKNOWN con motivo %s rechazado: %v", r, err)
		}
	}

	// Los motivos UNKNOWN pertenecen solo a UNKNOWN (C1: se evalúan en
	// lectura, nunca son estado persistido de OK/WARNING/CRITICAL).
	for _, e := range []Estado{EstadoOK, EstadoWarning, EstadoCritical} {
		bad := Sample{AgentID: "a", Ts: 1, Estado: e, Confidence: ConfidenceMeasured, Reason: string(ReasonStale)}
		if err := bad.Validate(); err == nil {
			t.Fatalf("motivo UNKNOWN aceptado en estado %s", e)
		}
	}

	// Estados y confidence fuera del contrato.
	if err := (Sample{AgentID: "a", Estado: "ok", Confidence: "measured", Reason: "x"}).Validate(); err == nil {
		t.Fatal("estado 'ok' (minúsculas) aceptado: el contrato es case-sensitive (§1.5, §5)")
	}
	if err := (Sample{AgentID: "a", Estado: EstadoOK, Confidence: "guess", Reason: "x"}).Validate(); err == nil {
		t.Fatal("confidence 'guess' aceptada")
	}

	// agent_id vacío (C4).
	if err := (Sample{Estado: EstadoOK, Confidence: ConfidenceMeasured, Reason: "x"}).Validate(); err == nil {
		t.Fatal("muestra sin agent_id aceptada")
	}

	// Attrs sobre el tope de 8 KB (S6a, §5).
	big := Sample{AgentID: "a", Estado: EstadoOK, Confidence: ConfidenceMeasured, Reason: "x",
		Attrs: map[string]any{"pad": strings.Repeat("x", AttrsBytesMax)}}
	if err := big.Validate(); err == nil {
		t.Fatal("attrs > 8 KB aceptados")
	}
}

// ---------------------------------------------------------------- EstadoConMotivo

// TestEstadoConMotivoInvariante: el par (estado, motivo) es inseparable — un
// estado no-OK SIN motivo es imposible de construir. Con el tipo esto es
// COMPILACIÓN (omitir el argumento del constructor no compila; el motivo de
// UNKNOWN es un StatusReason tipado, no un string); lo que la compilación no
// puede ver (la evasión EXPLÍCITA mediante casts: `StatusReason("")`,
// strings vacíos) la rechaza el constructor con panic, igual que un índice
// fuera de rango.
func TestEstadoConMotivoInvariante(t *testing.T) {
	// 1) Construcciones válidas: el motivo viaja SIEMPRE con el estado.
	parOK := OKMotivado("turno_en_curso")
	if parOK.Estado() != EstadoOK || parOK.Motivo() != "turno_en_curso" {
		t.Fatalf("OKMotivado = (%s,%s)", parOK.Estado(), parOK.Motivo())
	}
	parWarn := WarningMotivado("running_sin_avance")
	if parWarn.Estado() != EstadoWarning || parWarn.Motivo() == "" {
		t.Fatalf("WarningMotivado = (%s,%s)", parWarn.Estado(), parWarn.Motivo())
	}
	// El motivo libre específico de opencode (E1/D5) es representable:
	parCrit := CriticalMotivado("agent_turn_failed")
	if parCrit.Estado() != EstadoCritical || parCrit.Motivo() != "agent_turn_failed" {
		t.Fatalf("CriticalMotivado agent_turn_failed = (%s,%s)", parCrit.Estado(), parCrit.Motivo())
	}
	for _, r := range UnknownReasons() {
		par := UnknownMotivado(r)
		if par.Estado() != EstadoUnknown || par.Motivo() != string(r) {
			t.Fatalf("UnknownMotivado(%s) = (%s,%s)", r, par.Estado(), par.Motivo())
		}
	}
	// Invariante GENERAL del tipo: estado no-OK ⇒ motivo no vacío.
	for _, p := range []EstadoConMotivo{parOK, parWarn, parCrit,
		UnknownMotivado(ReasonStale), UnknownMotivado(ReasonDaemonNotRunning)} {
		if p.Estado() != EstadoOK && p.Motivo() == "" {
			t.Fatalf("estado %s sin motivo salió del tipo (invariante rota)", p.Estado())
		}
	}

	// 2) Evasión por cast → panic (la compilación no puede verla; el panic
	// la hace imposible de pasar inadvertida).
	panicCon := func(fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatal("la evasión NO entró en panic (la invariante quedó evadible)")
			}
		}()
		fn()
	}
	panicCon(func() { OKMotivado("") })
	panicCon(func() { WarningMotivado("   ") })
	panicCon(func() { CriticalMotivado("") })
	panicCon(func() { UnknownMotivado(StatusReason("")) })           // cast vacío
	panicCon(func() { UnknownMotivado(StatusReason("lo_que_sea")) }) // motivo libre en UNKNOWN
	// Los motivos de UNKNOWN pertenecen SOLO a UNKNOWN (§1.5/C1).
	panicCon(func() { OKMotivado(string(ReasonStale)) })
	panicCon(func() { WarningMotivado(string(ReasonDaemonNotRunning)) })
	panicCon(func() { CriticalMotivado(string(ReasonSchemaDrift)) })
	// ConSecundaria solo sobre UNKNOWN.
	panicCon(func() { OKMotivado("actividad").ConSecundaria(ReasonStale) })

	// 3) ConSecundaria: composición de presentación (C1) sin borrar la
	// causa específica (A1).
	comp := UnknownMotivado(ReasonDaemonNotRunning).ConSecundaria(ReasonSchemaDrift)
	if comp.Motivo() != "daemon_not_running + schema_drift" {
		t.Fatalf("composición = %q, want %q", comp.Motivo(), "daemon_not_running + schema_drift")
	}
	if got := UnknownMotivado(ReasonStale).ConSecundaria(ReasonStale).Motivo(); got != "stale" {
		t.Fatalf("secundaria == primaria no debe duplicar: %q", got)
	}
	if got := UnknownMotivado(ReasonStale).ConSecundaria("").Motivo(); got != "stale" {
		t.Fatalf("secundaria vacía no debe componer: %q", got)
	}

	// 4) Aplicar: la forma sancionada de poblar Sample.Estado/Reason.
	var s Sample
	s.Aplicar(parCrit)
	if s.Estado != EstadoCritical || s.Reason != "agent_turn_failed" {
		t.Fatalf("Aplicar = (%s,%s)", s.Estado, s.Reason)
	}
}

// TestEstadoConMotivoPersistido: la frontera externa (BD/outbox) reconstruye
// el par con ERROR (no panic) ante datos que violan el contrato — el caller
// degrada con honestidad (nunca presenta un estado sin motivo).
func TestEstadoConMotivoPersistido(t *testing.T) {
	if par, err := EstadoConMotivoPersistido("OK", "turno_succeeded"); err != nil || par.Estado() != EstadoOK || par.Motivo() != "turno_succeeded" {
		t.Fatalf("persistido válido rechazado: (%+v, %v)", par, err)
	}
	if _, err := EstadoConMotivoPersistido("UNKNOWN", "schema_drift"); err != nil {
		t.Fatalf("UNKNOWN persistido con motivo tipado rechazado: %v", err)
	}
	for _, bad := range [][2]string{
		{"", "x"},            // estado fuera del contrato
		{"OK", ""},           // estado sin motivo (§1.5)
		{"UNKNOWN", "libre"}, // UNKNOWN sin motivo tipado
		{"OK", "stale"},      // motivo de UNKNOWN en estado de régimen
		{"WARNING", "daemon_not_running"},
	} {
		if _, err := EstadoConMotivoPersistido(bad[0], bad[1]); err == nil {
			t.Fatalf("persistido inválido aceptado: %q/%q", bad[0], bad[1])
		}
	}
}

func TestMaxEstado(t *testing.T) {
	// Contrato del rollup (§5): OK < WARNING < CRITICAL; UNKNOWN cuenta aparte.
	cases := []struct {
		in   []Estado
		want Estado
	}{
		{nil, EstadoOK},
		{[]Estado{EstadoOK}, EstadoOK},
		{[]Estado{EstadoUnknown}, EstadoOK},
		{[]Estado{EstadoUnknown, EstadoOK, EstadoUnknown}, EstadoOK},
		{[]Estado{EstadoOK, EstadoWarning}, EstadoWarning},
		{[]Estado{EstadoOK, EstadoCritical}, EstadoCritical},
		{[]Estado{EstadoWarning, EstadoCritical, EstadoOK}, EstadoCritical},
		{[]Estado{EstadoUnknown, EstadoCritical}, EstadoCritical}, // UNKNOWN no compite, tampoco degrada
	}
	for _, c := range cases {
		if got := MaxEstado(c.in); got != c.want {
			t.Errorf("MaxEstado(%v) = %s, want %s", c.in, got, c.want)
		}
	}
	// Un UNKNOWN no eleva el máximo ni lo baja: se presenta aparte con motivo.
	if MaxEstado([]Estado{EstadoUnknown, EstadoWarning, EstadoUnknown}) != EstadoWarning {
		t.Fatal("UNKNOWN interfiere en max_estado (contrato §5: se cuenta aparte)")
	}
}

func TestEstadoSeverityYValidos(t *testing.T) {
	if !(EstadoOK.Severity() < EstadoWarning.Severity() && EstadoWarning.Severity() < EstadoCritical.Severity()) {
		t.Fatal("orden de severidad roto: OK < WARNING < CRITICAL (§5)")
	}
	if EstadoUnknown.Severity() >= 0 {
		t.Fatal("UNKNOWN no debe competir en la escala de severidad (cuenta aparte, §5)")
	}
	for _, e := range Estados() {
		if !e.Valid() {
			t.Fatalf("estado canónico %s no válido", e)
		}
	}
	for _, c := range Confidences() {
		if !c.Valid() {
			t.Fatalf("confidence canónica %s no válida", c)
		}
	}
	if (Estado("ok")).Valid() || (Confidence("unknown")).Valid() {
		t.Fatal("valores fuera del contrato aceptados")
	}
	if !EstadoUnknown.IsUnknown() {
		t.Fatal("IsUnknown roto")
	}
}
