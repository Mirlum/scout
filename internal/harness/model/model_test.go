package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Golden test for the state contract (§12 step 1): it pins the literal values
// that travel to the buffer (samples.estado, samples.confidence) and to the
// attrs JSON (status_reason). If a golden fails, the change is a CONTRACT
// change (§1.5): it must be made deliberately by regenerating the golden with
// SCOUT_GOLDEN_UPDATE=1.
//
// Regenerate: SCOUT_GOLDEN_UPDATE=1 go test ./internal/harness/model/

func TestContractGolden(t *testing.T) {
	contract := map[string]any{
		"estados":         Estados(),
		"confidences":     Confidences(),
		"unknown_reasons": UnknownReasons(),
		"severidad":       "OK(0) < WARNING(1) < CRITICAL(2); UNKNOWN(-1) is counted separately (max_estado, §5)",
		"attrs_bytes_max": AttrsBytesMax,
		"severities": map[string]int{
			string(EstadoOK):       EstadoOK.Severity(),
			string(EstadoWarning):  EstadoWarning.Severity(),
			string(EstadoCritical): EstadoCritical.Severity(),
			string(EstadoUnknown):  EstadoUnknown.Severity(),
		},
		"sample_ejemplo": Sample{
			AgentID:    "claude-code:<safe-source>:<native-id>",
			Ts:         1764806400000,
			Model:      "claude-sonnet-4-5",
			Estado:     EstadoOK,
			Confidence: ConfidenceMeasured,
			Reason:     "fuente_activa",
			Attrs:      map[string]any{"tool_calls": map[string]int{"read": 3}},
		},
	}
	got, err := json.MarshalIndent(contract, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')

	goldenPath := filepath.Join("testdata", "contract.golden.json")
	if os.Getenv("SCOUT_GOLDEN_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("contract golden missing (regenerate it with SCOUT_GOLDEN_UPDATE=1): %v", err)
	}
	if string(want) != string(got) {
		t.Fatalf("state contract differs from golden %s (§1.5):\n--- want ---\n%s\n--- got ---\n%s",
			goldenPath, want, got)
	}
}

func TestValidate(t *testing.T) {
	ok := func(s Sample) bool {
		err := s.Validate()
		return err == nil
	}

	// Fully valid sample.
	valid := Sample{
		AgentID:    "claude-code:h1/ses.jsonl:abc",
		Ts:         1764806400000,
		Model:      "m",
		Estado:     EstadoOK,
		Confidence: ConfidenceMeasured,
		Reason:     "fuente_activa",
	}
	if !ok(valid) {
		t.Fatalf("valid sample rejected: %v", valid.Validate())
	}

	// State without a reason: not a valid sample (§1.5).
	withoutReason := valid
	withoutReason.Reason = ""
	if err := withoutReason.Validate(); err == nil {
		t.Fatal("sample without a reason accepted (§1.5: a state without a reason is invalid)")
	}

	// UNKNOWN requires a typed reason from the §1.5 list.
	u := Sample{AgentID: "a", Ts: 1, Estado: EstadoUnknown, Confidence: ConfidenceMeasured, Reason: "fuente_activa"}
	if err := u.Validate(); err == nil {
		t.Fatal("UNKNOWN with a free-form reason accepted")
	}
	for _, r := range UnknownReasons() {
		u.Reason = string(r)
		if err := u.Validate(); err != nil {
			t.Fatalf("UNKNOWN with reason %s rejected: %v", r, err)
		}
	}

	// UNKNOWN reasons belong only to UNKNOWN (C1: they are evaluated on
	// read and are never a persisted state of OK/WARNING/CRITICAL).
	for _, e := range []Estado{EstadoOK, EstadoWarning, EstadoCritical} {
		bad := Sample{AgentID: "a", Ts: 1, Estado: e, Confidence: ConfidenceMeasured, Reason: string(ReasonStale)}
		if err := bad.Validate(); err == nil {
			t.Fatalf("UNKNOWN reason accepted in state %s", e)
		}
	}

	// States and confidence outside the contract.
	if err := (Sample{AgentID: "a", Estado: "ok", Confidence: "measured", Reason: "x"}).Validate(); err == nil {
		t.Fatal("state 'ok' (lowercase) accepted: the contract is case-sensitive (§1.5, §5)")
	}
	if err := (Sample{AgentID: "a", Estado: EstadoOK, Confidence: "guess", Reason: "x"}).Validate(); err == nil {
		t.Fatal("confidence 'guess' accepted")
	}

	// Empty agent_id (C4).
	if err := (Sample{Estado: EstadoOK, Confidence: ConfidenceMeasured, Reason: "x"}).Validate(); err == nil {
		t.Fatal("sample without agent_id accepted")
	}

	// Attrs above the 8 KB limit (S6a, §5).
	big := Sample{AgentID: "a", Estado: EstadoOK, Confidence: ConfidenceMeasured, Reason: "x",
		Attrs: map[string]any{"pad": strings.Repeat("x", AttrsBytesMax)}}
	if err := big.Validate(); err == nil {
		t.Fatal("attrs > 8 KB accepted")
	}
}

// --------------------------- EstadoConMotivo

// TestStateWithReasonInvariant: the (state, reason) pair is inseparable — a
// non-OK state WITHOUT a reason is impossible to construct. With the type,
// this is enforced at COMPILE TIME (omitting the constructor argument does
// not compile; the reason for UNKNOWN is a typed StatusReason, not a string).
// What compilation cannot detect (EXPLICIT evasion through casts:
// `StatusReason("")`, empty strings) is rejected by the constructor with a
// panic, just like an out-of-range index.
func TestStateWithReasonInvariant(t *testing.T) {
	// 1) Valid constructions: the reason ALWAYS travels with the state.
	okPair := OKMotivado("turno_en_curso")
	if okPair.Estado() != EstadoOK || okPair.Motivo() != "turno_en_curso" {
		t.Fatalf("OKMotivado = (%s,%s)", okPair.Estado(), okPair.Motivo())
	}
	warnPair := WarningMotivado("running_sin_avance")
	if warnPair.Estado() != EstadoWarning || warnPair.Motivo() == "" {
		t.Fatalf("WarningMotivado = (%s,%s)", warnPair.Estado(), warnPair.Motivo())
	}
	// The opencode-specific free-form reason (E1/D5) is representable:
	criticalPair := CriticalMotivado("agent_turn_failed")
	if criticalPair.Estado() != EstadoCritical || criticalPair.Motivo() != "agent_turn_failed" {
		t.Fatalf("CriticalMotivado agent_turn_failed = (%s,%s)", criticalPair.Estado(), criticalPair.Motivo())
	}
	for _, r := range UnknownReasons() {
		pair := UnknownMotivado(r)
		if pair.Estado() != EstadoUnknown || pair.Motivo() != string(r) {
			t.Fatalf("UnknownMotivado(%s) = (%s,%s)", r, pair.Estado(), pair.Motivo())
		}
	}
	// GENERAL type invariant: non-OK state ⇒ non-empty reason.
	for _, p := range []EstadoConMotivo{okPair, warnPair, criticalPair,
		UnknownMotivado(ReasonStale), UnknownMotivado(ReasonDaemonNotRunning)} {
		if p.Estado() != EstadoOK && p.Motivo() == "" {
			t.Fatalf("state %s without a reason escaped the type (broken invariant)", p.Estado())
		}
	}

	// 2) Evasion by cast → panic (compilation cannot detect it; the panic
	// makes it impossible to overlook).
	panicCon := func(fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatal("evasion did NOT panic (the invariant became evadable)")
			}
		}()
		fn()
	}
	panicCon(func() { OKMotivado("") })
	panicCon(func() { WarningMotivado("   ") })
	panicCon(func() { CriticalMotivado("") })
	panicCon(func() { UnknownMotivado(StatusReason("")) }) // empty cast
	// Free-form reason in UNKNOWN.
	panicCon(func() { UnknownMotivado(StatusReason("whatever_it_is")) })
	// UNKNOWN reasons belong ONLY to UNKNOWN (§1.5/C1).
	panicCon(func() { OKMotivado(string(ReasonStale)) })
	panicCon(func() { WarningMotivado(string(ReasonDaemonNotRunning)) })
	panicCon(func() { CriticalMotivado(string(ReasonSchemaDrift)) })
	// ConSecundaria only applies to UNKNOWN.
	panicCon(func() { OKMotivado("actividad").ConSecundaria(ReasonStale) })

	// 3) ConSecundaria: presentation composition (C1) without erasing the
	// specific cause (A1).
	composed := UnknownMotivado(ReasonDaemonNotRunning).ConSecundaria(ReasonSchemaDrift)
	if composed.Motivo() != "daemon_not_running + schema_drift" {
		t.Fatalf("composition = %q, want %q", composed.Motivo(), "daemon_not_running + schema_drift")
	}
	if got := UnknownMotivado(ReasonStale).ConSecundaria(ReasonStale).Motivo(); got != "stale" {
		t.Fatalf("secondary == primary must not duplicate: %q", got)
	}
	if got := UnknownMotivado(ReasonStale).ConSecundaria("").Motivo(); got != "stale" {
		t.Fatalf("empty secondary must not compose: %q", got)
	}

	// 4) Aplicar: the sanctioned way to populate Sample.Estado/Reason.
	var s Sample
	s.Aplicar(criticalPair)
	if s.Estado != EstadoCritical || s.Reason != "agent_turn_failed" {
		t.Fatalf("Aplicar = (%s,%s)", s.Estado, s.Reason)
	}
}

// TestPersistedStateWithReason: the external boundary (DB/outbox) reconstructs
// the pair with an ERROR (not a panic) for data that violates the contract —
// the caller degrades honestly (it never presents a state without a reason).
func TestPersistedStateWithReason(t *testing.T) {
	if pair, err := EstadoConMotivoPersistido("OK", "turno_succeeded"); err != nil || pair.Estado() != EstadoOK || pair.Motivo() != "turno_succeeded" {
		t.Fatalf("valid persisted pair rejected: (%+v, %v)", pair, err)
	}
	if _, err := EstadoConMotivoPersistido("UNKNOWN", "schema_drift"); err != nil {
		t.Fatalf("persisted UNKNOWN with typed reason rejected: %v", err)
	}
	for _, bad := range [][2]string{
		{"", "x"},           // state outside the contract
		{"OK", ""},          // state without a reason (§1.5)
		{"UNKNOWN", "free"}, // UNKNOWN without a typed reason
		{"OK", "stale"},     // UNKNOWN reason in a regular state
		{"WARNING", "daemon_not_running"},
	} {
		if _, err := EstadoConMotivoPersistido(bad[0], bad[1]); err == nil {
			t.Fatalf("invalid persisted pair accepted: %q/%q", bad[0], bad[1])
		}
	}
}

func TestMaxState(t *testing.T) {
	// Rollup contract (§5): OK < WARNING < CRITICAL; UNKNOWN is counted
	// separately.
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
		// UNKNOWN does not compete or degrade.
		{[]Estado{EstadoUnknown, EstadoCritical}, EstadoCritical},
	}
	for _, c := range cases {
		if got := MaxState(c.in); got != c.want {
			t.Errorf("MaxState(%v) = %s, want %s", c.in, got, c.want)
		}
	}
	// An UNKNOWN neither raises nor lowers the maximum: it is presented
	// separately with its reason.
	if MaxState([]Estado{EstadoUnknown, EstadoWarning, EstadoUnknown}) != EstadoWarning {
		t.Fatal("UNKNOWN interferes with max_estado (contract §5: counted separately)")
	}
}

func TestStateSeverityAndValidValues(t *testing.T) {
	if !(EstadoOK.Severity() < EstadoWarning.Severity() && EstadoWarning.Severity() < EstadoCritical.Severity()) {
		t.Fatal("severity order broken: OK < WARNING < CRITICAL (§5)")
	}
	if EstadoUnknown.Severity() >= 0 {
		t.Fatal("UNKNOWN must not compete on the severity scale (counted separately, §5)")
	}
	for _, e := range Estados() {
		if !e.Valid() {
			t.Fatalf("canonical state %s is invalid", e)
		}
	}
	for _, c := range Confidences() {
		if !c.Valid() {
			t.Fatalf("canonical confidence %s is invalid", c)
		}
	}
	if (Estado("ok")).Valid() || (Confidence("unknown")).Valid() {
		t.Fatal("values outside the contract accepted")
	}
	if !EstadoUnknown.IsUnknown() {
		t.Fatal("IsUnknown is broken")
	}
}
