package central

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mirlum/scout-contract/contract"
)

// APIError is a non-2xx response from the central service.
type APIError struct {
	StatusCode int
	Code       contract.ErrorCode
	Message    string
	Retryable  bool
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("central: HTTP %d: %s: %s (retryable=%v)", e.StatusCode, e.Code, e.Message, e.Retryable)
	}
	return fmt.Sprintf("central: HTTP %d", e.StatusCode)
}

// Client is the node-side signed HTTP client for the central wire contract.
type Client struct {
	BaseURL    string
	Identity   Identity
	HTTPClient *http.Client
	// Now is injectable for tests; nil means time.Now.
	Now func() time.Time
}

// NewClient builds a client for baseURL. Plain http is accepted only on
// loopback (development and tests); everything else requires https.
func NewClient(baseURL string, id Identity, hc *http.Client) (*Client, error) {
	norm, err := NormalizeCentralURL(baseURL)
	if err != nil {
		return nil, err
	}
	if id.PrivateKey == nil || len(id.PrivateKey) != 64 || id.KeyID == "" {
		return nil, errors.New("central: client requires a node identity")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{BaseURL: norm, Identity: id, HTTPClient: hc}, nil
}

// NormalizeCentralURL validates and canonicalizes the central base URL.
func NormalizeCentralURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("central: invalid URL: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("central: URL must use https or http")
	}
	if u.Host == "" {
		return "", errors.New("central: URL has no host")
	}
	if u.User != nil {
		return "", errors.New("central: URL must not contain credentials")
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return "", errors.New("central: http is only allowed on loopback; use https")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("central: URL must not contain query or fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c *Client) nowMS() int64 {
	if c.Now != nil {
		return c.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// EnrollOptions are the inputs of a node enrollment.
type EnrollOptions struct {
	Token         string
	InstanceID    string
	BinaryVersion string
	SchemaVersion string
}

// Enroll performs the signed enrollment and verifies the signed response
// against the central keys returned in it (trust on first use at enrollment).
// The caller persists the returned State, never the token.
func (c *Client) Enroll(ctx context.Context, opts EnrollOptions) (State, error) {
	if opts.Token == "" {
		return State{}, errors.New("central: enrollment token is required")
	}
	enrollReq := contract.EnrollRequest{
		InstanceID:    opts.InstanceID,
		PublicKey:     contract.EncodePublicKey(c.Identity.PublicKey),
		BinaryVersion: opts.BinaryVersion,
		SchemaVersion: opts.SchemaVersion,
		WireVersion:   contract.WireVersion,
	}
	if err := enrollReq.Validate(); err != nil {
		return State{}, fmt.Errorf("central: invalid enrollment request: %w", err)
	}
	body, err := contract.MarshalWire(enrollReq)
	if err != nil {
		return State{}, err
	}
	now := c.nowMS()
	nonce, err := contract.NewNonce()
	if err != nil {
		return State{}, err
	}
	sig := contract.Sign(c.Identity.PrivateKey, contract.EnrollSigningString(contract.EnrollSignInput{
		Token: opts.Token, WireVersion: contract.WireVersion, InstanceID: opts.InstanceID,
		KeyID: c.Identity.KeyID, TimestampMS: now, Nonce: nonce, Body: body,
	}))
	req, err := http.NewRequestWithContext(ctx, contract.MethodEnroll, c.BaseURL+contract.PathEnroll(), bytes.NewReader(body))
	if err != nil {
		return State{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(contract.HeaderEnrollToken, contract.EnrollTokenPrefix+opts.Token)
	req.Header.Set(contract.HeaderWire, strconv.Itoa(contract.WireVersion))
	req.Header.Set(contract.HeaderKeyID, c.Identity.KeyID)
	req.Header.Set(contract.HeaderTimestamp, strconv.FormatInt(now, 10))
	req.Header.Set(contract.HeaderNonce, nonce)
	req.Header.Set(contract.HeaderSignature, sig)

	status, hdr, respBody, err := c.do(req)
	if err != nil {
		return State{}, err
	}
	if status/100 != 2 {
		return State{}, errorFromResponse(status, respBody)
	}
	var out contract.EnrollResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return State{}, fmt.Errorf("central: decoding enrollment response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return State{}, fmt.Errorf("central: invalid enrollment response: %w", err)
	}
	if out.WireVersion != contract.WireVersion {
		return State{}, fmt.Errorf("central: negotiated wire version %d, want %d", out.WireVersion, contract.WireVersion)
	}
	if err := verifyCentralResponse(status, hdr, respBody, nonce, out.CentralKeys, c.nowMS()); err != nil {
		return State{}, err
	}
	return State{
		CentralURL:          c.BaseURL,
		NodeID:              out.NodeID,
		TenantID:            out.TenantID,
		GroupID:             out.GroupID,
		WireVersion:         out.WireVersion,
		CentralKeys:         out.CentralKeys,
		Limits:              out.Limits,
		HeartbeatIntervalMS: out.HeartbeatIntervalMS,
		DedupeWindowMS:      out.DedupeWindowMS,
		MinScoutVersion:     out.MinScoutVersion,
		EnrolledAtMS:        c.nowMS(),
	}, nil
}

// Heartbeat sends one signed heartbeat for the enrolled node. instanceID is
// the buffer instance id sourced by the caller (persisted in buffer meta in
// later phases). On success st.CentralKeys is refreshed if the response
// announces a key rotation.
func (c *Client) Heartbeat(ctx context.Context, st *State, hb contract.HeartbeatRequest, instanceID string) (contract.HeartbeatResponse, error) {
	if st == nil {
		return contract.HeartbeatResponse{}, errors.New("central: enrollment state is required")
	}
	if err := hb.Validate(); err != nil {
		return contract.HeartbeatResponse{}, fmt.Errorf("central: invalid heartbeat request: %w", err)
	}
	if !contract.ValidInstanceID(instanceID) {
		return contract.HeartbeatResponse{}, errors.New("central: a valid instance_id is required for heartbeat")
	}
	if st.WireVersion != contract.WireVersion {
		return contract.HeartbeatResponse{}, fmt.Errorf("central: unsupported wire version %d", st.WireVersion)
	}
	body, err := contract.MarshalWire(hb)
	if err != nil {
		return contract.HeartbeatResponse{}, err
	}
	status, hdr, respBody, nonce, err := c.doSigned(ctx, *st, instanceID, contract.MethodHeartbeat, contract.PathHeartbeat(st.NodeID), body)
	if err != nil {
		return contract.HeartbeatResponse{}, err
	}
	if status/100 != 2 {
		return contract.HeartbeatResponse{}, errorFromResponse(status, respBody)
	}
	var out contract.HeartbeatResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return contract.HeartbeatResponse{}, fmt.Errorf("central: decoding heartbeat response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return contract.HeartbeatResponse{}, fmt.Errorf("central: invalid heartbeat response: %w", err)
	}
	if err := verifyCentralResponse(status, hdr, respBody, nonce, st.CentralKeys, c.nowMS()); err != nil {
		return contract.HeartbeatResponse{}, err
	}
	if len(out.CentralKeys) > 0 {
		st.CentralKeys = out.CentralKeys
	}
	return out, nil
}

// PushOutbox sends one signed outbox batch and verifies the signed response.
// Per-item results are authoritative: the caller must apply terminal results
// (accepted, duplicate, non-retryable rejection) durably and keep retryable
// items pending.
func (c *Client) PushOutbox(ctx context.Context, st State, instanceID string, req contract.OutboxPushRequest) (contract.OutboxPushResponse, error) {
	if !contract.ValidInstanceID(instanceID) {
		return contract.OutboxPushResponse{}, errors.New("central: a valid instance_id is required for outbox push")
	}
	if st.WireVersion != contract.WireVersion {
		return contract.OutboxPushResponse{}, fmt.Errorf("central: unsupported wire version %d", st.WireVersion)
	}
	if err := req.ValidateEnvelope(st.Limits); err != nil {
		return contract.OutboxPushResponse{}, fmt.Errorf("central: invalid outbox batch envelope: %w", err)
	}
	body, err := contract.MarshalWire(req)
	if err != nil {
		return contract.OutboxPushResponse{}, err
	}
	if st.Limits.MaxBodyBytes > 0 && len(body) > st.Limits.MaxBodyBytes {
		return contract.OutboxPushResponse{}, &APIError{StatusCode: http.StatusRequestEntityTooLarge, Code: contract.CodePayloadTooLarge, Message: "batch body exceeds announced limit", Retryable: false}
	}
	status, hdr, respBody, nonce, err := c.doSigned(ctx, st, instanceID, contract.MethodOutboxPush, contract.PathOutbox(st.NodeID), body)
	if err != nil {
		return contract.OutboxPushResponse{}, err
	}
	if status/100 != 2 {
		return contract.OutboxPushResponse{}, errorFromResponse(status, respBody)
	}
	var out contract.OutboxPushResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return contract.OutboxPushResponse{}, fmt.Errorf("central: decoding outbox response: %w", err)
	}
	if err := out.Validate(req); err != nil {
		return contract.OutboxPushResponse{}, fmt.Errorf("central: invalid outbox response: %w", err)
	}
	if err := verifyCentralResponse(status, hdr, respBody, nonce, st.CentralKeys, c.nowMS()); err != nil {
		return contract.OutboxPushResponse{}, err
	}
	return out, nil
}

// PollTasks performs one signed task long-poll. A 204 response (signed empty
// body) yields (nil, nil). The caller must verify each returned task's
// signature with VerifyTask before acting on it.
func (c *Client) PollTasks(ctx context.Context, st State, instanceID string, waitMS int64) ([]contract.Task, error) {
	if !contract.ValidInstanceID(instanceID) {
		return nil, errors.New("central: a valid instance_id is required for task poll")
	}
	if st.WireVersion != contract.WireVersion {
		return nil, fmt.Errorf("central: unsupported wire version %d", st.WireVersion)
	}
	reqBody := contract.TaskPollRequest{WaitMS: waitMS}
	if err := reqBody.Validate(); err != nil {
		return nil, fmt.Errorf("central: invalid task poll request: %w", err)
	}
	body, err := contract.MarshalWire(reqBody)
	if err != nil {
		return nil, err
	}
	status, hdr, respBody, nonce, err := c.doSigned(ctx, st, instanceID, contract.MethodTaskPoll, contract.PathTasksPoll(st.NodeID), body)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		if err := verifyCentralResponse(status, hdr, respBody, nonce, st.CentralKeys, c.nowMS()); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if status/100 != 2 {
		return nil, errorFromResponse(status, respBody)
	}
	var out contract.TaskPollResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return nil, fmt.Errorf("central: decoding task poll response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return nil, fmt.Errorf("central: invalid task poll response: %w", err)
	}
	if err := verifyCentralResponse(status, hdr, respBody, nonce, st.CentralKeys, c.nowMS()); err != nil {
		return nil, err
	}
	return out.Tasks, nil
}

// VerifyTask verifies a task's central signature against the pinned central
// keys. It returns the signing central key or an error.
func VerifyTask(st State, task contract.Task) (contract.CentralKey, error) {
	for _, k := range st.CentralKeys {
		if k.KeyID != task.CentralKeyID {
			continue
		}
		pub, err := contract.DecodePublicKey(k.PublicKey)
		if err != nil {
			return contract.CentralKey{}, fmt.Errorf("central: invalid pinned key %s: %w", k.KeyID, err)
		}
		if !task.Verify(pub) {
			return contract.CentralKey{}, fmt.Errorf("central: task %s signature is invalid", task.TaskID)
		}
		return k, nil
	}
	return contract.CentralKey{}, fmt.Errorf("central: task %s signed by unknown central key %s", task.TaskID, task.CentralKeyID)
}

// UploadTaskResult uploads a terminal result with an idempotent PUT keyed by
// task_id. The same body returns 200 (recorded or duplicate); a conflicting
// body for an already terminal task returns 409.
func (c *Client) UploadTaskResult(ctx context.Context, st State, instanceID, taskID string, result contract.TaskResult) (contract.TaskResultResponse, error) {
	if !contract.ValidTaskID(taskID) {
		return contract.TaskResultResponse{}, errors.New("central: invalid task id")
	}
	if result.TaskID != taskID {
		return contract.TaskResultResponse{}, errors.New("central: result task_id does not match the path")
	}
	if !contract.ValidInstanceID(instanceID) {
		return contract.TaskResultResponse{}, errors.New("central: a valid instance_id is required for result upload")
	}
	if st.WireVersion != contract.WireVersion {
		return contract.TaskResultResponse{}, fmt.Errorf("central: unsupported wire version %d", st.WireVersion)
	}
	if err := result.ValidateShape(); err != nil {
		return contract.TaskResultResponse{}, fmt.Errorf("central: invalid task result: %w", err)
	}
	body, err := contract.MarshalWire(result)
	if err != nil {
		return contract.TaskResultResponse{}, err
	}
	if st.Limits.MaxResultBytes > 0 && len(body) > st.Limits.MaxResultBytes {
		return contract.TaskResultResponse{}, &APIError{StatusCode: http.StatusRequestEntityTooLarge, Code: contract.CodePayloadTooLarge, Message: "result exceeds announced limit", Retryable: false}
	}
	status, hdr, respBody, nonce, err := c.doSigned(ctx, st, instanceID, contract.MethodTaskResult, contract.PathTaskResult(st.NodeID, taskID), body)
	if err != nil {
		return contract.TaskResultResponse{}, err
	}
	if status/100 != 2 {
		return contract.TaskResultResponse{}, errorFromResponse(status, respBody)
	}
	var out contract.TaskResultResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return contract.TaskResultResponse{}, fmt.Errorf("central: decoding task result response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return contract.TaskResultResponse{}, fmt.Errorf("central: invalid task result response: %w", err)
	}
	if err := verifyCentralResponse(status, hdr, respBody, nonce, st.CentralKeys, c.nowMS()); err != nil {
		return contract.TaskResultResponse{}, err
	}
	return out, nil
}

// doSigned builds and signs an authenticated node request and returns the
// raw response plus the request nonce used for response verification.
func (c *Client) doSigned(ctx context.Context, st State, instanceID, method, path string, body []byte) (int, http.Header, []byte, string, error) {
	now := c.nowMS()
	nonce, err := contract.NewNonce()
	if err != nil {
		return 0, nil, nil, "", err
	}
	sig := contract.Sign(c.Identity.PrivateKey, contract.RequestSigningString(contract.RequestSignInput{
		Method: method, Path: path, WireVersion: st.WireVersion,
		NodeID: st.NodeID, InstanceID: instanceID, KeyID: c.Identity.KeyID,
		TimestampMS: now, Nonce: nonce, Body: body,
	}))
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(contract.HeaderWire, strconv.Itoa(st.WireVersion))
	req.Header.Set(contract.HeaderNode, st.NodeID)
	req.Header.Set(contract.HeaderInstance, instanceID)
	req.Header.Set(contract.HeaderKeyID, c.Identity.KeyID)
	req.Header.Set(contract.HeaderTimestamp, strconv.FormatInt(now, 10))
	req.Header.Set(contract.HeaderNonce, nonce)
	req.Header.Set(contract.HeaderSignature, sig)
	status, hdr, respBody, err := c.do(req)
	if err != nil {
		return 0, nil, nil, "", err
	}
	return status, hdr, respBody, nonce, nil
}

func (c *Client) do(req *http.Request) (int, http.Header, []byte, error) {
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, contract.MaxBodyBytes+1))
	if err != nil {
		return 0, nil, nil, err
	}
	if len(body) > contract.MaxBodyBytes {
		return 0, nil, nil, errors.New("central: response body exceeds the contract limit")
	}
	return resp.StatusCode, resp.Header, body, nil
}

func errorFromResponse(status int, body []byte) error {
	var er contract.ErrorResponse
	if err := contract.DecodeStrict(body, &er); err == nil && er.Error.Code != "" {
		return &APIError{StatusCode: status, Code: er.Error.Code, Message: er.Error.Message, Retryable: er.Error.Retryable}
	}
	return &APIError{StatusCode: status}
}

func verifyCentralResponse(status int, hdr http.Header, body []byte, requestNonce string, keys []contract.CentralKey, nowMS int64) error {
	keyID := hdr.Get(contract.HeaderCentralKeyID)
	tsStr := hdr.Get(contract.HeaderCentralTimestamp)
	nonce := hdr.Get(contract.HeaderCentralNonce)
	sig := hdr.Get(contract.HeaderCentralSignature)
	if keyID == "" || tsStr == "" || nonce == "" || sig == "" {
		return errors.New("central: response is not signed")
	}
	if nonce != requestNonce {
		return errors.New("central: response nonce does not match the request")
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return errors.New("central: response has an invalid timestamp")
	}
	if !contract.WithinSignatureWindow(ts, nowMS) {
		return errors.New("central: response timestamp is outside the signature window")
	}
	var pub []byte
	for _, k := range keys {
		if k.KeyID == keyID {
			p, err := contract.DecodePublicKey(k.PublicKey)
			if err != nil {
				return fmt.Errorf("central: invalid pinned central key: %w", err)
			}
			pub = p
			break
		}
	}
	if pub == nil {
		return fmt.Errorf("central: response signed by unknown central key %s", keyID)
	}
	msg := contract.ResponseSigningString(contract.ResponseSignInput{
		Status: status, RequestNonce: requestNonce, KeyID: keyID, TimestampMS: ts, Body: body,
	})
	if !contract.Verify(pub, msg, sig) {
		return errors.New("central: response signature is invalid")
	}
	return nil
}
