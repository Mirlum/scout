package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mirlum/scout-contract/contract"
)

// TestTruncatePayloadMatchesContract locks the three payload shapes produced
// by TruncatePayload to the wire contract: full sample, sample without attrs
// plus attrs_truncated (no __truncated__), and the minimal marker.
func TestTruncatePayloadMatchesContract(t *testing.T) {
	base := func(attrs map[string]any, model string) []byte {
		m := map[string]any{
			"agent_id":   "opencode:proj:ses_1",
			"ts":         int64(1767225540000),
			"estado":     "OK",
			"confidence": "measured",
			"reason":     "actividad_reciente",
		}
		if model != "" {
			m["model"] = model
		}
		if attrs != nil {
			m["attrs"] = attrs
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	t.Run("fits verbatim", func(t *testing.T) {
		in := string(base(map[string]any{"tool_calls": 3}, "gpt-5"))
		out := TruncatePayload([]byte(in), contract.MaxItemBytes)
		if out != in {
			t.Fatalf("payload within the limit changed:\n in: %s\nout: %s", in, out)
		}
		if err := contract.ValidateSamplePayload([]byte(out)); err != nil {
			t.Fatalf("contract rejects verbatim payload: %v", err)
		}
	})

	t.Run("attrs dropped with attrs_truncated only", func(t *testing.T) {
		in := base(map[string]any{"blob": strings.Repeat("a", 8100)}, "gpt-5")
		if len(in) <= contract.MaxItemBytes {
			t.Fatalf("test payload does not exceed the limit: %d", len(in))
		}
		out := TruncatePayload(in, contract.MaxItemBytes)
		if len(out) > contract.MaxItemBytes {
			t.Fatalf("output %d bytes exceeds the limit", len(out))
		}
		if !strings.Contains(out, `"attrs_truncated":true`) {
			t.Fatalf("missing attrs_truncated: %s", out)
		}
		if strings.Contains(out, `"__truncated__"`) || strings.Contains(out, `"bytes"`) {
			t.Fatalf("attrs-truncated shape must not carry the minimal marker: %s", out)
		}
		if err := contract.ValidateSamplePayload([]byte(out)); err != nil {
			t.Fatalf("contract rejects attrs-truncated payload: %v", err)
		}
	})

	t.Run("minimal marker when it still does not fit", func(t *testing.T) {
		in := base(nil, strings.Repeat("m", 9000))
		if len(in) <= contract.MaxItemBytes {
			t.Fatalf("test payload does not exceed the limit: %d", len(in))
		}
		out := TruncatePayload(in, contract.MaxItemBytes)
		if len(out) > contract.MaxItemBytes {
			t.Fatalf("output %d bytes exceeds the limit", len(out))
		}
		if !strings.Contains(out, `"__truncated__":true`) || !strings.Contains(out, `"bytes"`) {
			t.Fatalf("missing minimal marker: %s", out)
		}
		if strings.Contains(out, `"attrs_truncated"`) {
			t.Fatalf("minimal marker must not carry attrs_truncated: %s", out)
		}
		if err := contract.ValidateSamplePayload([]byte(out)); err != nil {
			t.Fatalf("contract rejects minimal marker: %v", err)
		}
	})
}
