package central

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mirlum/scout-contract/contract"
)

// SimulatorOptions configures the development-only fake central.
type SimulatorOptions struct {
	// Token is the one-time enrollment token. Required.
	Token string
	// TokenExpiresAtMS, when > 0, makes the token expire at that Unix ms.
	TokenExpiresAtMS int64
	TenantID         string
	GroupID          string
	// HeartbeatIntervalMS announced at enrollment (default: contract default).
	HeartbeatIntervalMS int64
	// DedupeWindowMS announced at enrollment (default: 60 days).
	DedupeWindowMS int64
	// MinScoutVersion announced at enrollment (default "0.0.0").
	MinScoutVersion string
	// Limits announced at enrollment (default: hard contract limits).
	Limits *contract.Limits
	// Now is injectable for tests; nil means time.Now.
	Now func() time.Time
	// CentralKey is the Ed25519 signing key; generated when nil.
	CentralKey ed25519.PrivateKey
	// RetryableOutboxIDs makes the simulator answer these outbox ids with a
	// retryable rejection (tests). Can be toggled with SetRetryableOutbox.
	RetryableOutboxIDs []uint64
}

type simNode struct {
	nodeID          string
	keyID           string
	publicKey       string
	tenantID        string
	groupID         string
	instanceID      string
	enrolledAtMS    int64
	lastHeartbeatMS int64
	heartbeatCount  int
	lastHeartbeat   contract.HeartbeatRequest
}

// Simulator is a minimal in-memory central implementing enrollment and
// heartbeat for development and tests. It is not a reference
// implementation of production policy (storage, tenancy, task queue).
type Simulator struct {
	token            string
	tokenExpiresAtMS int64
	tenantID         string
	groupID          string
	heartbeatMS      int64
	dedupeMS         int64
	minScoutVersion  string
	limits           contract.Limits
	now              func() time.Time
	priv             ed25519.PrivateKey
	keyID            string
	pub              string

	mu        sync.Mutex
	tokenUsed bool
	nodes     map[string]*simNode
	nonces    map[string]int64
	// outboxResults stores per-instance terminal results for dedupe:
	// key = nodeID + "\x00" + instanceID + "\x00" + outbox_id.
	outboxResults   map[string]contract.ItemResult
	retryableOutbox map[uint64]bool

	// Phase 3: tasks offered by long-poll until a terminal result arrives.
	tasks        map[string]contract.Task
	pendingTasks []string
	taskResults  map[string]simTaskResult
}

type simTaskResult struct {
	result contract.TaskResult
	raw    []byte
}

// NewSimulator validates options and creates a simulator.
func NewSimulator(opts SimulatorOptions) (*Simulator, error) {
	if opts.Token == "" {
		return nil, fmt.Errorf("simulate: token is required")
	}
	if opts.TenantID == "" {
		opts.TenantID = "tenant_sim"
	}
	if opts.GroupID == "" {
		opts.GroupID = "group_sim"
	}
	if opts.HeartbeatIntervalMS == 0 {
		opts.HeartbeatIntervalMS = contract.HeartbeatIntervalMS
	}
	if opts.DedupeWindowMS == 0 {
		opts.DedupeWindowMS = 60 * 24 * 3600 * 1000
	}
	if opts.MinScoutVersion == "" {
		opts.MinScoutVersion = "0.0.0"
	}
	if opts.Limits == nil {
		l := contract.DefaultLimits()
		opts.Limits = &l
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.CentralKey == nil {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("simulate: generating central key: %w", err)
		}
		opts.CentralKey = priv
	}
	if len(opts.CentralKey) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("simulate: invalid central key")
	}
	pub := opts.CentralKey.Public().(ed25519.PublicKey)
	retryableOutbox := make(map[uint64]bool, len(opts.RetryableOutboxIDs))
	for _, id := range opts.RetryableOutboxIDs {
		retryableOutbox[id] = true
	}
	return &Simulator{
		token:            opts.Token,
		tokenExpiresAtMS: opts.TokenExpiresAtMS,
		tenantID:         opts.TenantID,
		groupID:          opts.GroupID,
		heartbeatMS:      opts.HeartbeatIntervalMS,
		dedupeMS:         opts.DedupeWindowMS,
		minScoutVersion:  opts.MinScoutVersion,
		limits:           *opts.Limits,
		now:              opts.Now,
		priv:             opts.CentralKey,
		keyID:            contract.KeyIDFromPublicKey(pub),
		pub:              contract.EncodePublicKey(pub),
		nodes:            make(map[string]*simNode),
		nonces:           make(map[string]int64),
		outboxResults:    make(map[string]contract.ItemResult),
		retryableOutbox:  retryableOutbox,
		tasks:            make(map[string]contract.Task),
		taskResults:      make(map[string]simTaskResult),
	}, nil
}

// CentralKey returns the simulator's signing key id and public key.
func (s *Simulator) CentralKey() (keyID, publicKey string) { return s.keyID, s.pub }

// OutboxResult returns the stored result for an outbox item of an instance.
func (s *Simulator) OutboxResult(nodeID, instanceID string, outboxID uint64) (contract.ItemResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.outboxResults[outboxKey(nodeID, instanceID, outboxID)]
	return r, ok
}

// LastHeartbeat returns the last valid heartbeat request received for nodeID.
func (s *Simulator) LastHeartbeat(nodeID string) (contract.HeartbeatRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[nodeID]
	if !ok || n.heartbeatCount == 0 {
		return contract.HeartbeatRequest{}, false
	}
	return n.lastHeartbeat, true
}

// HeartbeatCount returns how many valid heartbeats the simulator received
// for nodeID (tests).
func (s *Simulator) HeartbeatCount(nodeID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := s.nodes[nodeID]; ok {
		return n.heartbeatCount
	}
	return 0
}

// AcceptedOutboxCount returns how many distinct outbox items the simulator
// accepted for nodeID (tests).
func (s *Simulator) AcceptedOutboxCount(nodeID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	prefix := nodeID + "\x00"
	for k, r := range s.outboxResults {
		if strings.HasPrefix(k, prefix) && r.Status == contract.ItemStatusAccepted {
			n++
		}
	}
	return n
}

// SetRetryableOutbox toggles a retryable rejection for an outbox id (tests).
func (s *Simulator) SetRetryableOutbox(outboxID uint64, retryable bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if retryable {
		s.retryableOutbox[outboxID] = true
	} else {
		delete(s.retryableOutbox, outboxID)
	}
}

func outboxKey(nodeID, instanceID string, outboxID uint64) string {
	return nodeID + "\x00" + instanceID + "\x00" + strconv.FormatUint(outboxID, 10)
}

// handleOutbox implements the outbox push of the wire contract: batch-envelope
// failures reject the whole request with no effect; with a valid envelope each
// item is validated and answered independently, and terminal results are
// deduplicated per (node, instance, outbox_id).
func (s *Simulator) handleOutbox(w http.ResponseWriter, r *http.Request, nodeID string) {
	if r.Method != contract.MethodOutboxPush {
		s.writeError(w, r, http.StatusMethodNotAllowed, contract.CodeBadRequest, "method not allowed")
		return
	}
	body, err := readLimited(r)
	if err != nil {
		s.writeError(w, r, http.StatusRequestEntityTooLarge, contract.CodePayloadTooLarge, "body too large")
		return
	}
	if r.Header.Get(contract.HeaderNode) != nodeID {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "node header does not match path")
		return
	}
	instanceID := r.Header.Get(contract.HeaderInstance)
	if !contract.ValidInstanceID(instanceID) {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid instance id")
		return
	}
	if r.Header.Get(contract.HeaderWire) != strconv.Itoa(contract.WireVersion) {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeWireVersionUnsupported, "unsupported wire version")
		return
	}
	keyID := r.Header.Get(contract.HeaderKeyID)
	ts, nonce, sig, ok := parseAuthHeaders(r)
	if !ok {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "missing or malformed authentication headers")
		return
	}
	if !contract.WithinSignatureWindow(ts, s.nowMS()) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeTimestampOutOfWindow, "timestamp outside the signature window")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	node, ok := s.nodes[nodeID]
	if !ok || node.keyID != keyID {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeKeyUnknown, "unknown node or key")
		return
	}
	pub, err := contract.DecodePublicKey(node.publicKey)
	if err != nil {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeKeyUnknown, "unknown node key")
		return
	}
	msg := contract.RequestSigningString(contract.RequestSignInput{
		Method: r.Method, Path: r.URL.Path, WireVersion: contract.WireVersion,
		NodeID: nodeID, InstanceID: instanceID, KeyID: keyID,
		TimestampMS: ts, Nonce: nonce, Body: body,
	})
	if !contract.Verify(pub, msg, sig) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeSignatureInvalid, "invalid request signature")
		return
	}
	if !s.useNonceLocked(nonce, ts) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeNonceReused, "nonce already used")
		return
	}
	var req contract.OutboxPushRequest
	if err := contract.DecodeStrict(body, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid JSON body")
		return
	}
	if err := req.ValidateEnvelope(s.limits); err != nil {
		status := http.StatusBadRequest
		code := codeFor(err, contract.CodeBadRequest)
		if code == contract.CodeBatchTooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		s.writeError(w, r, status, code, "invalid outbox batch envelope")
		return
	}
	itemErrs := req.ValidateItemsWithLimits(s.limits)
	results := make([]contract.ItemResult, 0, len(req.Items))
	var maxTerminal uint64
	for i, item := range req.Items {
		key := outboxKey(nodeID, instanceID, item.OutboxID)
		if s.retryableOutbox[item.OutboxID] {
			results = append(results, contract.ItemResult{
				OutboxID: item.OutboxID, Status: contract.ItemStatusRejected,
				Retryable: true, Code: contract.CodeUnavailable, Message: "try later",
			})
			continue
		}
		if prev, seen := s.outboxResults[key]; seen {
			res := prev
			if res.Status == contract.ItemStatusAccepted {
				res.Status = contract.ItemStatusDuplicate
			}
			results = append(results, res)
			if item.OutboxID > maxTerminal {
				maxTerminal = item.OutboxID
			}
			continue
		}
		if err := itemErrs[i]; err != nil {
			code := codeFor(err, contract.CodeMalformedItem)
			res := contract.ItemResult{OutboxID: item.OutboxID, Status: contract.ItemStatusRejected, Retryable: false, Code: code, Message: "item rejected"}
			s.outboxResults[key] = res
			results = append(results, res)
			if item.OutboxID > maxTerminal {
				maxTerminal = item.OutboxID
			}
			continue
		}
		res := contract.ItemResult{OutboxID: item.OutboxID, Status: contract.ItemStatusAccepted}
		s.outboxResults[key] = res
		results = append(results, res)
		if item.OutboxID > maxTerminal {
			maxTerminal = item.OutboxID
		}
	}
	resp := contract.OutboxPushResponse{Results: results, AckWatermark: maxTerminal}
	if err := resp.Validate(req); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "invalid simulated response")
		return
	}
	respBody, err := contract.MarshalWire(resp)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "could not encode response")
		return
	}
	s.writeSigned(w, http.StatusOK, nonce, respBody)
}

func (s *Simulator) nowMS() int64 { return s.now().UnixMilli() }

// ServeHTTP routes the two phase-1 operations: enrollment and heartbeat.
func (s *Simulator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == contract.PathEnroll():
		s.handleEnroll(w, r)
	case strings.HasPrefix(r.URL.Path, "/v1/nodes/"):
		rest := strings.TrimPrefix(r.URL.Path, "/v1/nodes/")
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && parts[0] != "" {
			switch parts[1] {
			case "heartbeat":
				s.handleHeartbeat(w, r, parts[0])
				return
			case "outbox":
				s.handleOutbox(w, r, parts[0])
				return
			}
		}
		if len(parts) == 3 && parts[0] != "" && parts[1] == "tasks" && parts[2] == "poll" {
			s.handleTaskPoll(w, r, parts[0])
			return
		}
		if len(parts) == 4 && parts[0] != "" && parts[1] == "tasks" && parts[3] == "result" {
			s.handleTaskResult(w, r, parts[0], parts[2])
			return
		}
		s.writeError(w, r, http.StatusNotFound, contract.CodeBadRequest, "unknown endpoint")
	default:
		s.writeError(w, r, http.StatusNotFound, contract.CodeBadRequest, "unknown endpoint")
	}
}

func (s *Simulator) handleEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != contract.MethodEnroll {
		s.writeError(w, r, http.StatusMethodNotAllowed, contract.CodeBadRequest, "method not allowed")
		return
	}
	body, err := readLimited(r)
	if err != nil {
		s.writeError(w, r, http.StatusRequestEntityTooLarge, contract.CodePayloadTooLarge, "body too large")
		return
	}
	var req contract.EnrollRequest
	if err := contract.DecodeStrict(body, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid JSON body")
		return
	}
	if err := req.Validate(); err != nil {
		s.writeError(w, r, http.StatusBadRequest, codeFor(err, contract.CodeBadRequest), "invalid enrollment request")
		return
	}
	auth := r.Header.Get(contract.HeaderEnrollToken)
	if !strings.HasPrefix(auth, contract.EnrollTokenPrefix) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeEnrollTokenInvalid, "missing enrollment token")
		return
	}
	token := strings.TrimPrefix(auth, contract.EnrollTokenPrefix)

	wireHeader := r.Header.Get(contract.HeaderWire)
	if wireHeader != strconv.Itoa(req.WireVersion) {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeWireVersionUnsupported, "wire version header does not match body")
		return
	}
	keyID := r.Header.Get(contract.HeaderKeyID)
	ts, nonce, sig, ok := parseAuthHeaders(r)
	if !ok {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "missing or malformed authentication headers")
		return
	}
	if !contract.WithinSignatureWindow(ts, s.nowMS()) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeTimestampOutOfWindow, "timestamp outside the signature window")
		return
	}
	pub, err := contract.DecodePublicKey(req.PublicKey)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid public key")
		return
	}
	if contract.KeyIDFromPublicKey(pub) != keyID {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeSignatureInvalid, "key id does not match public key")
		return
	}
	msg := contract.EnrollSigningString(contract.EnrollSignInput{
		Token: token, WireVersion: req.WireVersion, InstanceID: req.InstanceID,
		KeyID: keyID, TimestampMS: ts, Nonce: nonce, Body: body,
	})
	if !contract.Verify(pub, msg, sig) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeSignatureInvalid, "invalid enrollment signature")
		return
	}
	// The token is checked only after authenticating the node key so an
	// unauthenticated caller cannot burn the one-time token.
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.useNonceLocked(nonce, ts) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeNonceReused, "nonce already used")
		return
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeEnrollTokenInvalid, "invalid enrollment token")
		return
	}
	if s.tokenUsed {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeEnrollTokenUsed, "enrollment token already used")
		return
	}
	if s.tokenExpiresAtMS > 0 && s.nowMS() >= s.tokenExpiresAtMS {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeEnrollTokenExpired, "enrollment token expired")
		return
	}
	s.tokenUsed = true
	nodeID, err := s.newNodeIDLocked()
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "could not allocate node id")
		return
	}
	s.nodes[nodeID] = &simNode{
		nodeID: nodeID, keyID: keyID, publicKey: req.PublicKey,
		tenantID: s.tenantID, groupID: s.groupID, instanceID: req.InstanceID,
		enrolledAtMS: s.nowMS(),
	}
	enrollResp := contract.EnrollResponse{
		NodeID: nodeID, TenantID: s.tenantID, GroupID: s.groupID,
		WireVersion:         req.WireVersion,
		CentralKeys:         []contract.CentralKey{{KeyID: s.keyID, PublicKey: s.pub}},
		Limits:              s.limits,
		HeartbeatIntervalMS: s.heartbeatMS,
		DedupeWindowMS:      s.dedupeMS,
		MinScoutVersion:     s.minScoutVersion,
		ServerTimeMS:        s.nowMS(),
	}
	if err := enrollResp.Validate(); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "invalid simulated enrollment response")
		return
	}
	respBody, err := contract.MarshalWire(enrollResp)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "could not encode response")
		return
	}
	requestNonce := r.Header.Get(contract.HeaderNonce)
	s.writeSigned(w, http.StatusOK, requestNonce, respBody)
}

func (s *Simulator) handleHeartbeat(w http.ResponseWriter, r *http.Request, nodeID string) {
	if r.Method != contract.MethodHeartbeat {
		s.writeError(w, r, http.StatusMethodNotAllowed, contract.CodeBadRequest, "method not allowed")
		return
	}
	body, err := readLimited(r)
	if err != nil {
		s.writeError(w, r, http.StatusRequestEntityTooLarge, contract.CodePayloadTooLarge, "body too large")
		return
	}
	var hb contract.HeartbeatRequest
	if err := contract.DecodeStrict(body, &hb); err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid JSON body")
		return
	}
	if err := hb.Validate(); err != nil {
		s.writeError(w, r, http.StatusBadRequest, codeFor(err, contract.CodeBadRequest), "invalid heartbeat request")
		return
	}
	if r.Header.Get(contract.HeaderNode) != nodeID {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "node header does not match path")
		return
	}
	instanceID := r.Header.Get(contract.HeaderInstance)
	if !contract.ValidInstanceID(instanceID) {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid instance id")
		return
	}
	if r.Header.Get(contract.HeaderWire) != strconv.Itoa(hb.WireVersion) {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeWireVersionUnsupported, "wire version header does not match body")
		return
	}
	keyID := r.Header.Get(contract.HeaderKeyID)
	ts, nonce, sig, ok := parseAuthHeaders(r)
	if !ok {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "missing or malformed authentication headers")
		return
	}
	if !contract.WithinSignatureWindow(ts, s.nowMS()) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeTimestampOutOfWindow, "timestamp outside the signature window")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	node, ok := s.nodes[nodeID]
	if !ok || node.keyID != keyID {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeKeyUnknown, "unknown node or key")
		return
	}
	pub, err := contract.DecodePublicKey(node.publicKey)
	if err != nil {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeKeyUnknown, "unknown node key")
		return
	}
	msg := contract.RequestSigningString(contract.RequestSignInput{
		Method: r.Method, Path: r.URL.Path, WireVersion: hb.WireVersion,
		NodeID: nodeID, InstanceID: instanceID, KeyID: keyID,
		TimestampMS: ts, Nonce: nonce, Body: body,
	})
	if !contract.Verify(pub, msg, sig) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeSignatureInvalid, "invalid request signature")
		return
	}
	if !s.useNonceLocked(nonce, ts) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeNonceReused, "nonce already used")
		return
	}
	if node.instanceID == "" {
		node.instanceID = instanceID
	} else if node.instanceID != instanceID {
		// A new buffer instance supersedes the old one for this node.
		node.instanceID = instanceID
	}
	node.lastHeartbeatMS = s.nowMS()
	node.heartbeatCount++
	node.lastHeartbeat = hb
	var acked []contract.DiscardedRangeAck
	for _, gap := range hb.Outbox.Discarded {
		acked = append(acked, contract.DiscardedRangeAck{From: gap.From, To: gap.To, Reason: gap.Reason})
	}
	respBody, err := contract.MarshalWire(contract.HeartbeatResponse{
		ServerTimeMS:   s.nowMS(),
		AckedDiscarded: acked,
		CentralKeys:    []contract.CentralKey{{KeyID: s.keyID, PublicKey: s.pub}},
	})
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "could not encode response")
		return
	}
	s.writeSigned(w, http.StatusOK, nonce, respBody)
}

func (s *Simulator) useNonceLocked(nonce string, tsMS int64) bool {
	now := s.nowMS()
	horizon := now - 2*contract.SignatureWindowMS
	for n, exp := range s.nonces {
		if exp < horizon {
			delete(s.nonces, n)
		}
	}
	if _, seen := s.nonces[nonce]; seen {
		return false
	}
	s.nonces[nonce] = tsMS + 2*contract.SignatureWindowMS
	return true
}

func (s *Simulator) newNodeIDLocked() (string, error) {
	for i := 0; i < 8; i++ {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		id := "node_" + hex.EncodeToString(b[:])
		if _, exists := s.nodes[id]; !exists {
			return id, nil
		}
	}
	return "", fmt.Errorf("simulate: could not allocate a unique node id")
}

func (s *Simulator) writeSigned(w http.ResponseWriter, status int, requestNonce string, body []byte) {
	ts := s.nowMS()
	sig := contract.Sign(s.priv, contract.ResponseSigningString(contract.ResponseSignInput{
		Status: status, RequestNonce: requestNonce, KeyID: s.keyID, TimestampMS: ts, Body: body,
	}))
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set(contract.HeaderCentralKeyID, s.keyID)
	h.Set(contract.HeaderCentralTimestamp, strconv.FormatInt(ts, 10))
	h.Set(contract.HeaderCentralNonce, requestNonce)
	h.Set(contract.HeaderCentralSignature, sig)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *Simulator) writeError(w http.ResponseWriter, r *http.Request, status int, code contract.ErrorCode, msg string) {
	body, _ := contract.MarshalWire(contract.ErrorResponse{Error: contract.ErrorBody{
		Code: code, Message: msg, Retryable: contract.DefaultRetryable(code),
	}})
	s.writeSigned(w, status, r.Header.Get(contract.HeaderNonce), body)
}

func parseAuthHeaders(r *http.Request) (ts int64, nonce, sig string, ok bool) {
	tsStr := r.Header.Get(contract.HeaderTimestamp)
	nonce = r.Header.Get(contract.HeaderNonce)
	sig = r.Header.Get(contract.HeaderSignature)
	if tsStr == "" || nonce == "" || sig == "" || !contract.ValidNonce(nonce) {
		return 0, "", "", false
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || ts <= 0 {
		return 0, "", "", false
	}
	return ts, nonce, sig, true
}

func readLimited(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, contract.MaxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > contract.MaxBodyBytes {
		return nil, fmt.Errorf("too large")
	}
	return body, nil
}

func codeFor(err error, fallback contract.ErrorCode) contract.ErrorCode {
	if c := contract.ErrorCodeOf(err); c != "" {
		return c
	}
	return fallback
}
