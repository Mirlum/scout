// Command scout-simnode is a development-only fake Scout node. It speaks the
// wire contract against a central service so the central team can test
// enrollment, request authentication and heartbeats without installing Scout.
//
// It is not a product component: it holds its Ed25519 seed in a local state
// file in plain text and only exists for integration tests and demos.
package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mirlum/scout-contract/contract"
)

type state struct {
	CentralURL      string                `json:"central_url"`
	SeedHex         string                `json:"seed_hex"`
	InstanceID      string                `json:"instance_id"`
	NodeID          string                `json:"node_id,omitempty"`
	TenantID        string                `json:"tenant_id,omitempty"`
	GroupID         string                `json:"group_id,omitempty"`
	CentralKeys     []contract.CentralKey `json:"central_keys,omitempty"`
	Limits          *contract.Limits      `json:"limits,omitempty"`
	HeartbeatMS     int64                 `json:"heartbeat_interval_ms,omitempty"`
	DedupeWindowMS  int64                 `json:"dedupe_window_ms,omitempty"`
	MinScoutVersion string                `json:"min_scout_version,omitempty"`
	DaemonStartedMS int64                 `json:"daemon_started_at_ms,omitempty"`
	ConfigRevision  uint64                `json:"config_revision,omitempty"`
	// TaskResults keeps the terminal result per task_id so a re-offered task
	// returns the stored result without re-executing it (simnode has no
	// real inbox; this small map is its persisted idempotency record).
	TaskResults map[string]json.RawMessage `json:"task_results,omitempty"`
}

func main() {
	var (
		central      = flag.String("central", "", "central base URL (https, or http on loopback for dev)")
		token        = flag.String("token", "", "one-time enrollment token (required on first run)")
		statePath    = flag.String("state", "simnode-state.json", "state file path")
		once         = flag.Bool("once", false, "enroll if needed, send one heartbeat, answer queued tasks once and exit")
		interval     = flag.Duration("interval", 0, "heartbeat interval (default: interval announced at enrollment)")
		taskPoll     = flag.Duration("task-poll", time.Second, "task poll interval when capabilities are enabled (0 disables task polling)")
		binaryVer    = flag.String("binary-version", "1.0.0-simnode", "reported binary version")
		schemaVer    = flag.String("schema-version", "1.8", "reported buffer schema version")
		capabilities = flag.String("capabilities", "observer.reconcile_now@1,observer.config.patch@1", "enabled task capabilities as type@version,... (empty for none)")
		timeout      = flag.Duration("timeout", 10*time.Second, "per-request timeout")
	)
	flag.Parse()

	if *central == "" {
		fatal("-central is required")
	}
	base, err := normalizeCentralURL(*central)
	if err != nil {
		fatal("%v", err)
	}
	caps, err := parseCapabilities(*capabilities)
	if err != nil {
		fatal("%v", err)
	}
	st, err := loadState(*statePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fatal("state: %v", err)
	}
	if st == nil {
		st = &state{CentralURL: base}
		if err := st.initKeyMaterial(); err != nil {
			fatal("key material: %v", err)
		}
	}
	if st.CentralURL == "" {
		st.CentralURL = base
	}
	if st.CentralURL != base {
		fatal("state belongs to central %s, not %s (use another -state file)", st.CentralURL, base)
	}
	priv, err := st.privateKey()
	if err != nil {
		fatal("%v", err)
	}
	client := &http.Client{Timeout: *timeout}
	ctx := &runCtx{base: base, client: client, st: st, priv: priv, statePath: *statePath, binaryVer: *binaryVer, schemaVer: *schemaVer, caps: caps}

	if st.NodeID == "" {
		if *token == "" {
			fatal("node is not enrolled: -token is required")
		}
		if err := ctx.enroll(*token); err != nil {
			fatal("enroll: %v", err)
		}
		fmt.Printf("enrolled node_id=%s tenant=%s group=%s\n", st.NodeID, st.TenantID, st.GroupID)
	} else if *token != "" {
		fmt.Fprintln(os.Stderr, "note: already enrolled; -token ignored")
	}

	if err := ctx.heartbeat(); err != nil {
		fatal("heartbeat: %v", err)
	}
	if *once {
		if len(caps) > 0 {
			if err := ctx.processTasksOnce(); err != nil {
				fatal("tasks: %v", err)
			}
		}
		return
	}
	wait := *interval
	if wait <= 0 {
		wait = time.Duration(st.HeartbeatMS) * time.Millisecond
		if wait <= 0 {
			wait = time.Duration(contract.HeartbeatIntervalMS) * time.Millisecond
		}
	}
	fmt.Printf("heartbeating every %s (Ctrl+C to stop)\n", wait)
	if len(caps) > 0 && *taskPoll > 0 {
		fmt.Printf("polling tasks every %s (capabilities: %d)\n", *taskPoll, len(caps))
	}
	t := time.NewTicker(wait)
	defer t.Stop()
	var taskC <-chan time.Time
	if len(caps) > 0 && *taskPoll > 0 {
		tt := time.NewTicker(*taskPoll)
		defer tt.Stop()
		taskC = tt.C
	}
	for {
		select {
		case <-t.C:
			if err := ctx.heartbeat(); err != nil {
				fmt.Fprintf(os.Stderr, "heartbeat: %v\n", err)
			}
		case <-taskC:
			if err := ctx.processTasksOnce(); err != nil {
				fmt.Fprintf(os.Stderr, "tasks: %v\n", err)
			}
		}
	}
}

type runCtx struct {
	base      string
	client    *http.Client
	st        *state
	priv      ed25519.PrivateKey
	statePath string
	binaryVer string
	schemaVer string
	caps      []contract.TaskCapability
	// pending results whose upload failed; retried on the next task tick.
	pending []contract.TaskResult
}

func (c *runCtx) keyID() string {
	return contract.KeyIDFromPublicKey(c.priv.Public().(ed25519.PublicKey))
}

func (c *runCtx) enroll(token string) error {
	enrollReq := contract.EnrollRequest{
		InstanceID:    c.st.InstanceID,
		PublicKey:     contract.EncodePublicKey(c.priv.Public().(ed25519.PublicKey)),
		BinaryVersion: c.binaryVer,
		SchemaVersion: c.schemaVer,
		WireVersion:   contract.WireVersion,
	}
	if err := enrollReq.Validate(); err != nil {
		return err
	}
	body, err := contract.MarshalWire(enrollReq)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	nonce, err := contract.NewNonce()
	if err != nil {
		return err
	}
	sig := contract.Sign(c.priv, contract.EnrollSigningString(contract.EnrollSignInput{
		Token: token, WireVersion: contract.WireVersion, InstanceID: c.st.InstanceID,
		KeyID: c.keyID(), TimestampMS: now, Nonce: nonce, Body: body,
	}))
	req, err := http.NewRequest(contract.MethodEnroll, c.base+contract.PathEnroll(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(contract.HeaderEnrollToken, contract.EnrollTokenPrefix+token)
	req.Header.Set(contract.HeaderWire, strconv.Itoa(contract.WireVersion))
	req.Header.Set(contract.HeaderKeyID, c.keyID())
	req.Header.Set(contract.HeaderTimestamp, strconv.FormatInt(now, 10))
	req.Header.Set(contract.HeaderNonce, nonce)
	req.Header.Set(contract.HeaderSignature, sig)
	resp, respBody, err := c.do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return errorFromBody(resp.StatusCode, respBody)
	}
	var out contract.EnrollResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return fmt.Errorf("invalid response: %w", err)
	}
	if err := verifyCentralResponse(resp, respBody, nonce, out.CentralKeys, time.Now().UnixMilli()); err != nil {
		return err
	}
	c.st.NodeID = out.NodeID
	c.st.TenantID = out.TenantID
	c.st.GroupID = out.GroupID
	c.st.CentralKeys = out.CentralKeys
	limits := out.Limits
	c.st.Limits = &limits
	c.st.HeartbeatMS = out.HeartbeatIntervalMS
	c.st.DedupeWindowMS = out.DedupeWindowMS
	c.st.MinScoutVersion = out.MinScoutVersion
	if c.st.DaemonStartedMS == 0 {
		c.st.DaemonStartedMS = time.Now().UnixMilli()
	}
	c.st.CentralURL = c.base
	return saveState(c.statePath, c.st)
}

func (c *runCtx) heartbeat() error {
	if c.st.NodeID == "" {
		return errors.New("not enrolled")
	}
	if c.st.DaemonStartedMS == 0 {
		c.st.DaemonStartedMS = time.Now().UnixMilli()
	}
	hb := contract.HeartbeatRequest{
		BinaryVersion:     c.binaryVer,
		SchemaVersion:     c.schemaVer,
		WireVersion:       contract.WireVersion,
		DaemonStartedAtMS: c.st.DaemonStartedMS,
		LastSampleAtMS:    nil,
		Outbox:            contract.OutboxState{PendingCount: 0},
		Capabilities:      c.caps,
		ConfigRevision:    c.st.ConfigRevision,
	}
	if err := hb.Validate(); err != nil {
		return err
	}
	body, err := contract.MarshalWire(hb)
	if err != nil {
		return err
	}
	path := contract.PathHeartbeat(c.st.NodeID)
	now := time.Now().UnixMilli()
	nonce, err := contract.NewNonce()
	if err != nil {
		return err
	}
	sig := contract.Sign(c.priv, contract.RequestSigningString(contract.RequestSignInput{
		Method: http.MethodPost, Path: path, WireVersion: contract.WireVersion,
		NodeID: c.st.NodeID, InstanceID: c.st.InstanceID, KeyID: c.keyID(),
		TimestampMS: now, Nonce: nonce, Body: body,
	}))
	req, err := http.NewRequest(contract.MethodHeartbeat, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(contract.HeaderWire, strconv.Itoa(contract.WireVersion))
	req.Header.Set(contract.HeaderNode, c.st.NodeID)
	req.Header.Set(contract.HeaderInstance, c.st.InstanceID)
	req.Header.Set(contract.HeaderKeyID, c.keyID())
	req.Header.Set(contract.HeaderTimestamp, strconv.FormatInt(now, 10))
	req.Header.Set(contract.HeaderNonce, nonce)
	req.Header.Set(contract.HeaderSignature, sig)
	resp, respBody, err := c.do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return errorFromBody(resp.StatusCode, respBody)
	}
	var out contract.HeartbeatResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return fmt.Errorf("invalid response: %w", err)
	}
	if err := verifyCentralResponse(resp, respBody, nonce, c.st.CentralKeys, time.Now().UnixMilli()); err != nil {
		return err
	}
	if len(out.CentralKeys) > 0 {
		c.st.CentralKeys = out.CentralKeys
	}
	if err := saveState(c.statePath, c.st); err != nil {
		return err
	}
	fmt.Printf("heartbeat ok: server_time_ms=%d acked_discarded=%d\n", out.ServerTimeMS, len(out.AckedDiscarded))
	return nil
}

func (c *runCtx) do(req *http.Request) (*http.Response, []byte, error) {
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, contract.MaxBodyBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(body) > contract.MaxBodyBytes {
		return nil, nil, fmt.Errorf("response body exceeds %d bytes", contract.MaxBodyBytes)
	}
	return resp, body, nil
}

func verifyCentralResponse(resp *http.Response, body []byte, requestNonce string, keys []contract.CentralKey, nowMS int64) error {
	keyID := resp.Header.Get(contract.HeaderCentralKeyID)
	tsStr := resp.Header.Get(contract.HeaderCentralTimestamp)
	nonce := resp.Header.Get(contract.HeaderCentralNonce)
	sig := resp.Header.Get(contract.HeaderCentralSignature)
	if keyID == "" || tsStr == "" || nonce == "" || sig == "" {
		return errors.New("central response is not signed")
	}
	if nonce != requestNonce {
		return errors.New("central response nonce does not match the request")
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return errors.New("central response has invalid timestamp")
	}
	if !contract.WithinSignatureWindow(ts, nowMS) {
		return errors.New("central response timestamp is outside the signature window")
	}
	var pub ed25519.PublicKey
	for _, k := range keys {
		if k.KeyID == keyID {
			p, err := contract.DecodePublicKey(k.PublicKey)
			if err != nil {
				return err
			}
			pub = p
			break
		}
	}
	if pub == nil {
		return fmt.Errorf("central response signed by unknown key %s", keyID)
	}
	if !contract.Verify(pub, contract.ResponseSigningString(contract.ResponseSignInput{
		Status: resp.StatusCode, RequestNonce: requestNonce, KeyID: keyID, TimestampMS: ts, Body: body,
	}), sig) {
		return errors.New("central response signature is invalid")
	}
	return nil
}

func errorFromBody(status int, body []byte) error {
	var er contract.ErrorResponse
	if err := contract.DecodeStrict(body, &er); err == nil && er.Error.Code != "" {
		return fmt.Errorf("central returned HTTP %d: %s: %s (retryable=%v)", status, er.Error.Code, er.Error.Message, er.Error.Retryable)
	}
	return fmt.Errorf("central returned HTTP %d", status)
}

func parseCapabilities(s string) ([]contract.TaskCapability, error) {
	out := make([]contract.TaskCapability, 0)
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		bits := strings.Split(part, "@")
		if len(bits) != 2 {
			return nil, fmt.Errorf("capability %q: expected type@version", part)
		}
		v, err := strconv.Atoi(bits[1])
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("capability %q: invalid version", part)
		}
		c := contract.TaskCapability{Type: bits[0], Version: v}
		if !contract.CatalogSupports(c.Type, c.Version) {
			return nil, fmt.Errorf("capability %q: not in the contract catalog", part)
		}
		out = append(out, c)
	}
	return out, nil
}

func normalizeCentralURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid -central URL: %v", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("-central URL must be http(s)")
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return "", errors.New("-central must use https unless the host is loopback")
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *state) initKeyMaterial() error {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	_ = pub
	s.SeedHex = hex.EncodeToString(priv.Seed())
	id, err := contract.NewInstanceID()
	if err != nil {
		return err
	}
	s.InstanceID = id
	return nil
}

func (s *state) privateKey() (ed25519.PrivateKey, error) {
	seed, err := hex.DecodeString(s.SeedHex)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("state: invalid seed")
	}
	if !contract.ValidInstanceID(s.InstanceID) {
		return nil, errors.New("state: invalid instance_id")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func loadState(path string) (*state, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s state
	if err := json.Unmarshal(b, &s); err != nil { // local state file, not a wire message
		return nil, err
	}
	return &s, nil
}

func saveState(path string, s *state) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "scout-simnode: "+format+"\n", args...)
	os.Exit(1)
}
