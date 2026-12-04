package model

import "testing"

func TestEstadosPlaceholder(t *testing.T) {
	// Placeholder del scaffold: fija el contrato de estados y confidence
	// (§1.5) tal como los usará todo el pipeline (M1.1, §12 paso 1).
	for _, e := range []Estado{EstadoOK, EstadoWarning, EstadoCritical, EstadoUnknown} {
		if e == "" {
			t.Fatal("estado vacío en el contrato")
		}
	}
	for _, c := range []Confidence{ConfidenceMeasured, ConfidenceEstimated} {
		if c == "" {
			t.Fatal("confidence vacía en el contrato")
		}
	}
}
