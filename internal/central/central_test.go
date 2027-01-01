package central

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout-contract/contract"
)

func fixedNow(tm time.Time) func() time.Time { return func() time.Time { return tm } }

func testInstanceID(t *testing.T) string {
	t.Helper()
	id, err := contract.NewInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func newTestSim(t *testing.T, token string, now *time.Time) (*Simulator, *httptest.Server) {
	t.Helper()
	opts := SimulatorOptions{Token: token, Now: func() time.Time { return *now }}
	sim, err := NewSimulator(opts)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim)
	t.Cleanup(srv.Close)
	return sim, srv
}

func TestIdentityPersistsAndIsStable(t *testing.T) {
	dir := t.TempDir()
	id1, created, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("first call should create the identity")
	}
	id2, created, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("second call should reuse the identity")
	}
	if id1.KeyID != id2.KeyID || id1.SeedHex() != id2.SeedHex() {
		t.Fatal("identity changed across loads")
	}
	if got := contract.KeyIDFromPublicKey(id1.PublicKey); got != id1.KeyID {
		t.Fatalf("key id mismatch: %s vs %s", got, id1.KeyID)
	}
	if err := os.WriteFile(filepath.Join(dir, identityFile), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(dir); err == nil {
		t.Fatal("corrupt key file should fail, not regenerate silently")
	}
}

func TestEnrollAndHeartbeat(t *testing.T) {
	now := time.UnixMilli(1767225600000)
	sim, srv := newTestSim(t, "tok_test", &now)
	dir := t.TempDir()
	id, _, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(srv.URL, id, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.Now = fixedNow(now)
	instance := testInstanceID(t)
	st, err := client.Enroll(context.Background(), EnrollOptions{
		Token: "tok_test", InstanceID: instance, BinaryVersion: "1.21.0", SchemaVersion: "1.8",
	})
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	if err := st.Validate(); err != nil {
		t.Fatalf("State.Validate: %v", err)
	}
	if st.NodeID == "" || st.WireVersion != contract.WireVersion {
		t.Fatalf("unexpected state: %+v", st)
	}
	if len(st.CentralKeys) != 1 {
		t.Fatalf("expected one pinned central key, got %d", len(st.CentralKeys))
	}
	simKeyID, simPub := sim.CentralKey()
	if st.CentralKeys[0].KeyID != simKeyID || st.CentralKeys[0].PublicKey != simPub {
		t.Fatal("pinned central key does not match the simulator")
	}
	if err := SaveState(dir, st); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NodeID != st.NodeID {
		t.Fatal("state did not persist")
	}

	// A signed heartbeat succeeds.
	hb := contract.HeartbeatRequest{
		BinaryVersion: "1.21.0", SchemaVersion: "1.8", WireVersion: contract.WireVersion,
		DaemonStartedAtMS: now.UnixMilli(), Capabilities: []contract.TaskCapability{},
	}
	resp, err := client.Heartbeat(context.Background(), &st, hb, instance)
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if resp.ServerTimeMS != now.UnixMilli() {
		t.Fatalf("server time = %d, want %d", resp.ServerTimeMS, now.UnixMilli())
	}

	// The token is single-use.
	client2, err := NewClient(srv.URL, id, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	client2.Now = fixedNow(now)
	_, err = client2.Enroll(context.Background(), EnrollOptions{Token: "tok_test", InstanceID: instance, BinaryVersion: "1.21.0", SchemaVersion: "1.8"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != contract.CodeEnrollTokenUsed {
		t.Fatalf("second enroll error = %v, want enroll_token_used", err)
	}

	// A heartbeat with a different key is rejected as unknown.
	otherID, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	otherClient, err := NewClient(srv.URL, otherID, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	otherClient.Now = fixedNow(now)
	_, err = otherClient.Heartbeat(context.Background(), &st, hb, instance)
	if !errors.As(err, &apiErr) || apiErr.Code != contract.CodeKeyUnknown {
		t.Fatalf("other-key heartbeat error = %v, want key_unknown", err)
	}
}

func TestEnrollErrors(t *testing.T) {
	now := time.UnixMilli(1767225600000)
	t.Run("invalid token", func(t *testing.T) {
		_, srv := newTestSim(t, "tok_right", &now)
		id, _ := NewIdentity()
		client, err := NewClient(srv.URL, id, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		client.Now = fixedNow(now)
		_, err = client.Enroll(context.Background(), EnrollOptions{Token: "tok_wrong", BinaryVersion: "1.21.0", SchemaVersion: "1.8"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != contract.CodeEnrollTokenInvalid {
			t.Fatalf("error = %v, want enroll_token_invalid", err)
		}
	})
	t.Run("expired token", func(t *testing.T) {
		sim, err := NewSimulator(SimulatorOptions{
			Token: "tok_old", TokenExpiresAtMS: now.UnixMilli() - 1,
			Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(sim)
		defer srv.Close()
		id, _ := NewIdentity()
		client, err := NewClient(srv.URL, id, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		client.Now = fixedNow(now)
		_, err = client.Enroll(context.Background(), EnrollOptions{Token: "tok_old", BinaryVersion: "1.21.0", SchemaVersion: "1.8"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != contract.CodeEnrollTokenExpired {
			t.Fatalf("error = %v, want enroll_token_expired", err)
		}
	})
	t.Run("timestamp outside window", func(t *testing.T) {
		_, srv := newTestSim(t, "tok_right", &now)
		id, _ := NewIdentity()
		client, err := NewClient(srv.URL, id, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		client.Now = fixedNow(now)
		client.Now = func() time.Time { return now.Add(time.Hour) }
		_, err = client.Enroll(context.Background(), EnrollOptions{Token: "tok_right", BinaryVersion: "1.21.0", SchemaVersion: "1.8"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != contract.CodeTimestampOutOfWindow {
			t.Fatalf("error = %v, want timestamp_out_of_window", err)
		}
	})
	t.Run("plain http not allowed off loopback", func(t *testing.T) {
		if _, err := NormalizeCentralURL("http://central.example"); err == nil {
			t.Fatal("http off loopback must be rejected")
		}
		if _, err := NormalizeCentralURL("http://127.0.0.1:8787"); err != nil {
			t.Fatalf("loopback http should be allowed: %v", err)
		}
		if _, err := NormalizeCentralURL("https://user:pass@central.example"); err == nil {
			t.Fatal("credentials in URL must be rejected")
		}
	})
}

func TestInvalidAndReplayedRequestsRejected(t *testing.T) {
	now := time.UnixMilli(1767225600000)
	sim, err := NewSimulator(SimulatorOptions{Token: "tok_test", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim)
	defer srv.Close()
	id, _ := NewIdentity()
	client, err := NewClient(srv.URL, id, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.Now = fixedNow(now)
	instance := testInstanceID(t)
	st, err := client.Enroll(context.Background(), EnrollOptions{Token: "tok_test", InstanceID: instance, BinaryVersion: "1.21.0", SchemaVersion: "1.8"})
	if err != nil {
		t.Fatal(err)
	}

	// Build a valid signed heartbeat by hand so we can replay and tamper it.
	hb := contract.HeartbeatRequest{
		BinaryVersion: "1.21.0", SchemaVersion: "1.8", WireVersion: contract.WireVersion,
		DaemonStartedAtMS: now.UnixMilli(), Capabilities: []contract.TaskCapability{},
	}
	body, _ := json.Marshal(hb)
	nonce, _ := contract.NewNonce()
	ts := now.UnixMilli()
	path := contract.PathHeartbeat(st.NodeID)
	sig := contract.Sign(id.PrivateKey, contract.RequestSigningString(contract.RequestSignInput{
		Method: http.MethodPost, Path: path, WireVersion: contract.WireVersion,
		NodeID: st.NodeID, InstanceID: instance, KeyID: id.KeyID,
		TimestampMS: ts, Nonce: nonce, Body: body,
	}))
	send := func(b []byte, nonce, sig string) *APIError {
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(contract.HeaderWire, "1")
		req.Header.Set(contract.HeaderNode, st.NodeID)
		req.Header.Set(contract.HeaderInstance, instance)
		req.Header.Set(contract.HeaderKeyID, id.KeyID)
		req.Header.Set(contract.HeaderTimestamp, "1767225600000")
		req.Header.Set(contract.HeaderNonce, nonce)
		req.Header.Set(contract.HeaderSignature, sig)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == 200 {
			return nil
		}
		var er contract.ErrorResponse
		if err := json.Unmarshal(raw, &er); err != nil {
			t.Fatalf("error body: %v", err)
		}
		return &APIError{StatusCode: resp.StatusCode, Code: er.Error.Code, Message: er.Error.Message}
	}

	if e := send(body, nonce, sig); e != nil {
		t.Fatalf("first valid heartbeat rejected: %v", e)
	}
	if e := send(body, nonce, sig); e == nil || e.Code != contract.CodeNonceReused {
		t.Fatalf("replayed nonce: %v, want nonce_reused", e)
	}

	// Tampered body with the original signature.
	nonce2, _ := contract.NewNonce()
	tampered := bytes.Replace(body, []byte(`"1.21.0"`), []byte(`"9.9.9"`), 1)
	if e := send(tampered, nonce2, sig); e == nil || e.Code != contract.CodeSignatureInvalid {
		t.Fatalf("tampered body: %v, want signature_invalid", e)
	}

	// A tampered response from the central is rejected by the client even
	// though the body is still valid JSON and the headers are authentic.
	sim3, err := NewSimulator(SimulatorOptions{Token: "tok_resp", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		sim3.ServeHTTP(rec, r)
		b := bytes.ReplaceAll(rec.Body.Bytes(), []byte("tenant_sim"), []byte("tenant_XXX"))
		for k, vs := range rec.Header() {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(b)
	}))
	defer proxy.Close()
	id3, _ := NewIdentity()
	c3, err := NewClient(proxy.URL, id3, proxy.Client())
	if err != nil {
		t.Fatal(err)
	}
	c3.Now = fixedNow(now)
	if _, err := c3.Enroll(context.Background(), EnrollOptions{Token: "tok_resp", BinaryVersion: "1.21.0", SchemaVersion: "1.8"}); err == nil || !strings.Contains(err.Error(), "signature is invalid") {
		t.Fatalf("tampered response error = %v, want signature invalid", err)
	}
}

func TestHeartbeatRequiresInstanceAndValidInput(t *testing.T) {
	id, _ := NewIdentity()
	c, err := NewClient("https://central.example", id, nil)
	if err != nil {
		t.Fatal(err)
	}
	st := &State{NodeID: "node_1", WireVersion: contract.WireVersion}
	hb := contract.HeartbeatRequest{BinaryVersion: "1.0.0", SchemaVersion: "1.8", WireVersion: 1, DaemonStartedAtMS: 1}
	if _, err := c.Heartbeat(context.Background(), st, hb, ""); err == nil {
		t.Fatal("empty instance id must be rejected")
	}
	if _, err := c.Heartbeat(context.Background(), st, contract.HeartbeatRequest{}, testInstanceID(t)); err == nil {
		t.Fatal("invalid heartbeat request must be rejected")
	}
}

// TestNetworkCanary checks that nothing planted locally leaks into the bytes
// the node sends over the network (body and headers), except the one-time
// token in the enrollment Authorization header.
func TestNetworkCanary(t *testing.T) {
	now := time.UnixMilli(1767225600000)
	sim, err := NewSimulator(SimulatorOptions{Token: "tok_canary_123", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	var captured []string
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var b strings.Builder
		b.WriteString(r.Method + " " + r.URL.String() + "\n")
		for k, vs := range r.Header {
			for _, v := range vs {
				b.WriteString(k + ": " + v + "\n")
			}
		}
		b.Write(body)
		captured = append(captured, b.String())
		sim.ServeHTTP(w, r)
	}))
	defer capture.Close()

	dir := t.TempDir()
	const sentinel = "CANARY-SECRET-PROMPT-7f3a"
	if err := os.WriteFile(filepath.Join(dir, "hash.key"), []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "conversation.jsonl"), []byte(`{"content":"`+sentinel+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	id, _, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(capture.URL, id, capture.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.Now = fixedNow(now)
	instance := testInstanceID(t)
	st, err := client.Enroll(context.Background(), EnrollOptions{
		Token: "tok_canary_123", InstanceID: instance, BinaryVersion: "1.21.0", SchemaVersion: "1.8",
	})
	if err != nil {
		t.Fatal(err)
	}
	hb := contract.HeartbeatRequest{
		BinaryVersion: "1.21.0", SchemaVersion: "1.8", WireVersion: contract.WireVersion,
		DaemonStartedAtMS: now.UnixMilli(), Capabilities: []contract.TaskCapability{},
	}
	if _, err := client.Heartbeat(context.Background(), &st, hb, instance); err != nil {
		t.Fatal(err)
	}
	if len(captured) != 2 {
		t.Fatalf("captured %d requests, want 2", len(captured))
	}
	seed := id.PrivateKey.Seed()
	seedHex := hex.EncodeToString(seed)
	seedB64 := base64.StdEncoding.EncodeToString(seed)
	keyB64 := base64.StdEncoding.EncodeToString(id.PrivateKey)
	for i, req := range captured {
		for _, secret := range []string{sentinel, seedHex, seedB64, keyB64, dir} {
			if strings.Contains(req, secret) {
				t.Errorf("request %d leaks local secret %q", i, secret)
			}
		}
		// The public key is not a secret and is expected at enrollment, but
		// the private seed must never appear in any header or body.
		if strings.Contains(strings.ToLower(req), seedHex[:16]) {
			t.Errorf("request %d contains a piece of the private seed", i)
		}
	}
	// The enrollment token appears only in the Authorization header of the
	// enrollment request, never in a body or in the heartbeat.
	if !strings.Contains(captured[0], "Authorization: Scout-Enroll tok_canary_123") {
		t.Error("enrollment request should carry the token in the Authorization header")
	}
	withoutAuth := strings.ReplaceAll(captured[0], "Authorization: Scout-Enroll tok_canary_123", "")
	if strings.Contains(withoutAuth, "tok_canary_123") {
		t.Error("enrollment token leaked outside the Authorization header")
	}
	if strings.Contains(captured[1], "tok_canary_123") {
		t.Error("heartbeat must not carry the enrollment token")
	}
}

func TestCanarySeedNotInStateFile(t *testing.T) {
	dir := t.TempDir()
	id, _, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1767225600000)
	_, srv := newTestSim(t, "tok_state", &now)
	client, err := NewClient(srv.URL, id, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.Now = fixedNow(now)
	st, err := client.Enroll(context.Background(), EnrollOptions{Token: "tok_state", InstanceID: testInstanceID(t), BinaryVersion: "1.21.0", SchemaVersion: "1.8"})
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveState(dir, st); err != nil {
		t.Fatal(err)
	}
	stateBytes, err := os.ReadFile(StatePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateBytes), id.SeedHex()) {
		t.Fatal("enrollment state contains the private seed")
	}
	if strings.Contains(string(stateBytes), "tok_state") {
		t.Fatal("enrollment state contains the enrollment token")
	}
}
