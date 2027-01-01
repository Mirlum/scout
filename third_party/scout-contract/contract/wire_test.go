package contract

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"testing"
)

type strictSample struct {
	A int    `json:"a"`
	B string `json:"b,omitempty"`
}

func TestDecodeStrict(t *testing.T) {
	cases := []struct {
		name string
		in   string
		ok   bool
	}{
		{"valid", `{"a":1,"b":"x"}`, true},
		{"unknown field", `{"a":1,"zz":true}`, false},
		{"duplicate key at top", `{"a":1,"a":2}`, false},
		{"trailing data", `{"a":1} {"a":2}`, false},
		{"not an object", `[1,2,3]`, false},
		{"null", `null`, false},
		{"empty", ``, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var v strictSample
			err := DecodeStrict([]byte(tc.in), &v)
			if tc.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.ok {
				if err == nil {
					t.Fatal("expected error")
				}
				if ErrorCodeOf(err) != CodeBadRequest {
					t.Fatalf("code = %q, want %q", ErrorCodeOf(err), CodeBadRequest)
				}
			}
		})
	}
	// Duplicate keys inside a json.RawMessage field are detected because the
	// scanner walks the whole document, not only struct fields.
	type withRaw struct {
		Raw json.RawMessage `json:"raw"`
	}
	var wr withRaw
	if err := DecodeStrict([]byte(`{"raw":{"k":1,"k":2}}`), &wr); err == nil {
		t.Fatal("duplicate key inside RawMessage must be rejected")
	}
	if err := DecodeStrict([]byte(`{"raw":[{"k":1},{"k":2,"k":3}]}`), &wr); err == nil {
		t.Fatal("duplicate key inside an array element must be rejected")
	}
}

func TestMarshalWireKeepsTaskArgsBytesVerbatim(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.Public().(ed25519.PublicKey)
	args := json.RawMessage("{\n  \"note\": \"<a> & b\"\n}")
	task := Task{
		TaskID: "task_1", Type: TaskReconcileNow, Version: 1, Args: args,
		IssuedAtMS: 1000, ExpiresAtMS: 2000,
	}
	if err := SignTask(priv, &task); err != nil {
		t.Fatal(err)
	}
	if bytes.ContainsAny(task.Args, "\n") {
		t.Fatalf("SignTask did not compact args: %s", task.Args)
	}
	// Signing after compaction and verifying over the wire must agree even
	// with characters that json.Marshal would HTML-escape.
	wire, err := MarshalWire(TaskPollResponse{Tasks: []Task{task}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wire, []byte(`\u003c`)) || bytes.Contains(wire, []byte(`\u0026`)) {
		t.Fatalf("MarshalWire HTML-escaped task args: %s", wire)
	}
	if !bytes.Contains(wire, []byte(`<a> & b`)) {
		t.Fatalf("MarshalWire lost the literal args bytes: %s", wire)
	}
	var got TaskPollResponse
	if err := DecodeStrict(wire, &got); err != nil {
		t.Fatalf("DecodeStrict roundtrip: %v", err)
	}
	if !got.Tasks[0].Verify(pub) {
		t.Fatal("signature verification failed after MarshalWire roundtrip")
	}
	// Documents why MarshalWire exists: plain json.Marshal would escape the
	// raw args and change the signed bytes on the wire.
	plain, err := json.Marshal(TaskPollResponse{Tasks: []Task{task}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(plain, []byte(`\u003c`)) {
		t.Fatal("test assumption broken: json.Marshal is expected to HTML-escape RawMessage")
	}
	var tampered TaskPollResponse
	if err := json.Unmarshal(plain, &tampered); err != nil {
		t.Fatal(err)
	}
	if tampered.Tasks[0].Verify(pub) {
		t.Fatal("args escaped by json.Marshal should not verify")
	}
}
