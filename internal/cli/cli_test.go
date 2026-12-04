package cli

import (
	"bytes"
	"strings"
	"testing"
)

// TestVersionPlaceholder verifica que el root del scaffold responde --version
// y version con la versión inyectada. Placeholder hasta los comandos reales
// (M1.4, §12 paso 5).
func TestVersionPlaceholder(t *testing.T) {
	Version = "scaffold-test"
	for _, args := range [][]string{{"--version"}, {"version"}} {
		var out bytes.Buffer
		root := NewRootCmd()
		root.SetOut(&out)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute(%v): %v", args, err)
		}
		if got := out.String(); !strings.Contains(got, "agentwatch version scaffold-test") {
			t.Errorf("Execute(%v) = %q, quiero 'agentwatch version scaffold-test'", args, got)
		}
	}
}
