package central

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/mirlum/scout-contract/contract"
)

// QueueTask signs a task with the simulator's central key and offers it on
// the next long-poll (re-offered until a terminal result arrives, the task is
// removed, or tests stop polling). It is a test/development helper.
func (s *Simulator) QueueTask(taskID, taskType string, version int, args json.RawMessage, issuedAtMS, expiresAtMS int64) (contract.Task, error) {
	if args == nil {
		args = json.RawMessage(`{}`)
	}
	task := contract.Task{
		TaskID: taskID, Type: taskType, Version: version, Args: args,
		IssuedAtMS: issuedAtMS, ExpiresAtMS: expiresAtMS,
	}
	if err := contract.SignTask(s.priv, &task); err != nil {
		return contract.Task{}, err
	}
	if err := task.Validate(); err != nil {
		return contract.Task{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tasks[taskID]; exists {
		return contract.Task{}, &APIError{StatusCode: http.StatusConflict, Code: contract.CodeBadRequest, Message: "task already queued"}
	}
	s.tasks[taskID] = task
	s.pendingTasks = append(s.pendingTasks, taskID)
	return task, nil
}

// TaskResult returns the recorded terminal result for taskID (tests).
func (s *Simulator) TaskResult(taskID string) (contract.TaskResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.taskResults[taskID]
	if !ok {
		return contract.TaskResult{}, false
	}
	return r.result, true
}

// ReofferTask makes an already known task (even one with a recorded result)
// pending again so the next poll delivers it as a duplicate (tests).
func (s *Simulator) ReofferTask(taskID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[taskID]; !ok {
		return &APIError{StatusCode: http.StatusNotFound, Code: contract.CodeBadRequest, Message: "unknown task"}
	}
	for _, id := range s.pendingTasks {
		if id == taskID {
			return nil
		}
	}
	s.pendingTasks = append([]string{taskID}, s.pendingTasks...)
	return nil
}

// RemoveQueuedTask drops a task that has not received a result (tests can use
// it to simulate a task that disappears before delivery).
func (s *Simulator) RemoveQueuedTask(taskID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[taskID]; !ok {
		return
	}
	if _, done := s.taskResults[taskID]; done {
		return
	}
	delete(s.tasks, taskID)
	for i, id := range s.pendingTasks {
		if id == taskID {
			s.pendingTasks = append(s.pendingTasks[:i], s.pendingTasks[i+1:]...)
			break
		}
	}
}

// authNodeLocked authenticates a signed node request while s.mu is held. It
// writes the error response itself and returns ok=false on failure.
func (s *Simulator) authNodeLocked(w http.ResponseWriter, r *http.Request, nodeID string, body []byte) (instanceID string, ok bool) {
	if r.Header.Get(contract.HeaderNode) != nodeID {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "node header does not match path")
		return "", false
	}
	instanceID = r.Header.Get(contract.HeaderInstance)
	if !contract.ValidInstanceID(instanceID) {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid instance id")
		return "", false
	}
	if r.Header.Get(contract.HeaderWire) != strconv.Itoa(contract.WireVersion) {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeWireVersionUnsupported, "unsupported wire version")
		return "", false
	}
	keyID := r.Header.Get(contract.HeaderKeyID)
	ts, nonce, sig, ok := parseAuthHeaders(r)
	if !ok {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "missing or malformed authentication headers")
		return "", false
	}
	if !contract.WithinSignatureWindow(ts, s.nowMS()) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeTimestampOutOfWindow, "timestamp outside the signature window")
		return "", false
	}
	node, found := s.nodes[nodeID]
	if !found || node.keyID != keyID {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeKeyUnknown, "unknown node or key")
		return "", false
	}
	pub, err := contract.DecodePublicKey(node.publicKey)
	if err != nil {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeKeyUnknown, "unknown node key")
		return "", false
	}
	msg := contract.RequestSigningString(contract.RequestSignInput{
		Method: r.Method, Path: r.URL.Path, WireVersion: contract.WireVersion,
		NodeID: nodeID, InstanceID: instanceID, KeyID: keyID,
		TimestampMS: ts, Nonce: nonce, Body: body,
	})
	if !contract.Verify(pub, msg, sig) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeSignatureInvalid, "invalid request signature")
		return "", false
	}
	if !s.useNonceLocked(nonce, ts) {
		s.writeError(w, r, http.StatusUnauthorized, contract.CodeNonceReused, "nonce already used")
		return "", false
	}
	return instanceID, true
}

// handleTaskPoll implements the task long-poll. The simulator returns queued
// tasks immediately (200) or an empty signed 204; re-offering the same task
// until a result arrives is harmless for idempotent clients.
func (s *Simulator) handleTaskPoll(w http.ResponseWriter, r *http.Request, nodeID string) {
	if r.Method != contract.MethodTaskPoll {
		s.writeError(w, r, http.StatusMethodNotAllowed, contract.CodeBadRequest, "method not allowed")
		return
	}
	body, err := readLimited(r)
	if err != nil {
		s.writeError(w, r, http.StatusRequestEntityTooLarge, contract.CodePayloadTooLarge, "body too large")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.authNodeLocked(w, r, nodeID, body); !ok {
		return
	}
	var req contract.TaskPollRequest
	if err := contract.DecodeStrict(body, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid JSON body")
		return
	}
	if err := req.Validate(); err != nil {
		s.writeError(w, r, http.StatusBadRequest, codeFor(err, contract.CodeBadRequest), "invalid task poll request")
		return
	}
	requestNonce := r.Header.Get(contract.HeaderNonce)
	if len(s.pendingTasks) == 0 {
		s.writeSigned(w, http.StatusNoContent, requestNonce, nil)
		return
	}
	n := len(s.pendingTasks)
	if n > contract.MaxTasksPerPoll {
		n = contract.MaxTasksPerPoll
	}
	tasks := make([]contract.Task, 0, n)
	for _, id := range s.pendingTasks[:n] {
		tasks = append(tasks, s.tasks[id])
	}
	resp := contract.TaskPollResponse{Tasks: tasks}
	if err := resp.Validate(); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "invalid simulated poll response")
		return
	}
	respBody, err := contract.MarshalWire(resp)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, contract.CodeInternalError, "could not encode response")
		return
	}
	s.writeSigned(w, http.StatusOK, requestNonce, respBody)
}

// handleTaskResult implements the idempotent result upload keyed by task_id.
func (s *Simulator) handleTaskResult(w http.ResponseWriter, r *http.Request, nodeID, taskID string) {
	if r.Method != contract.MethodTaskResult {
		s.writeError(w, r, http.StatusMethodNotAllowed, contract.CodeBadRequest, "method not allowed")
		return
	}
	body, err := readLimited(r)
	if err != nil {
		s.writeError(w, r, http.StatusRequestEntityTooLarge, contract.CodePayloadTooLarge, "body too large")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.authNodeLocked(w, r, nodeID, body); !ok {
		return
	}
	var res contract.TaskResult
	if err := contract.DecodeStrict(body, &res); err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid JSON body")
		return
	}
	if res.TaskID != taskID {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "task_id does not match path")
		return
	}
	task, ok := s.tasks[taskID]
	if !ok {
		s.writeError(w, r, http.StatusNotFound, contract.CodeBadRequest, "unknown task")
		return
	}
	if err := contract.ValidateTaskResult(task.Type, task.Version, res, s.limits.MaxResultBytes); err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "invalid task result")
		return
	}
	raw, err := contract.MarshalWire(res)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, contract.CodeBadRequest, "cannot encode task result")
		return
	}
	requestNonce := r.Header.Get(contract.HeaderNonce)
	if prev, done := s.taskResults[taskID]; done {
		if bytes.Equal(prev.raw, raw) {
			respBody, _ := contract.MarshalWire(contract.TaskResultResponse{Status: "duplicate"})
			s.writeSigned(w, http.StatusOK, requestNonce, respBody)
			return
		}
		s.writeError(w, r, http.StatusConflict, contract.ErrorCode("result_conflict"), "a different terminal result is already recorded")
		return
	}
	s.taskResults[taskID] = simTaskResult{result: res, raw: raw}
	for i, id := range s.pendingTasks {
		if id == taskID {
			s.pendingTasks = append(s.pendingTasks[:i], s.pendingTasks[i+1:]...)
			break
		}
	}
	respBody, _ := contract.MarshalWire(contract.TaskResultResponse{Status: "recorded"})
	s.writeSigned(w, http.StatusOK, requestNonce, respBody)
}
