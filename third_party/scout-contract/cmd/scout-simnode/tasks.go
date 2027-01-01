package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/mirlum/scout-contract/contract"
	"github.com/mirlum/scout-contract/eval"
)

func (c *runCtx) signedRequest(method, path string, body []byte) (*http.Response, []byte, string, error) {
	now := time.Now().UnixMilli()
	nonce, err := contract.NewNonce()
	if err != nil {
		return nil, nil, "", err
	}
	sig := contract.Sign(c.priv, contract.RequestSigningString(contract.RequestSignInput{
		Method: method, Path: path, WireVersion: contract.WireVersion,
		NodeID: c.st.NodeID, InstanceID: c.st.InstanceID, KeyID: c.keyID(),
		TimestampMS: now, Nonce: nonce, Body: body,
	}))
	req, err := http.NewRequest(method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(contract.HeaderWire, fmt.Sprint(contract.WireVersion))
	req.Header.Set(contract.HeaderNode, c.st.NodeID)
	req.Header.Set(contract.HeaderInstance, c.st.InstanceID)
	req.Header.Set(contract.HeaderKeyID, c.keyID())
	req.Header.Set(contract.HeaderTimestamp, fmt.Sprint(now))
	req.Header.Set(contract.HeaderNonce, nonce)
	req.Header.Set(contract.HeaderSignature, sig)
	resp, respBody, err := c.do(req)
	if err != nil {
		return nil, nil, "", err
	}
	return resp, respBody, nonce, nil
}

func (c *runCtx) pollTasks(waitMS int64) ([]contract.Task, error) {
	reqBody := contract.TaskPollRequest{WaitMS: waitMS}
	if err := reqBody.Validate(); err != nil {
		return nil, err
	}
	body, err := contract.MarshalWire(reqBody)
	if err != nil {
		return nil, err
	}
	resp, respBody, nonce, err := c.signedRequest(contract.MethodTaskPoll, contract.PathTasksPoll(c.st.NodeID), body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNoContent {
		if err := verifyCentralResponse(resp, respBody, nonce, c.st.CentralKeys, time.Now().UnixMilli()); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if resp.StatusCode/100 != 2 {
		return nil, errorFromBody(resp.StatusCode, respBody)
	}
	var out contract.TaskPollResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return nil, fmt.Errorf("decode poll response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return nil, fmt.Errorf("invalid poll response: %w", err)
	}
	if err := verifyCentralResponse(resp, respBody, nonce, c.st.CentralKeys, time.Now().UnixMilli()); err != nil {
		return nil, err
	}
	return out.Tasks, nil
}

func (c *runCtx) uploadTaskResult(res contract.TaskResult) error {
	body, err := contract.MarshalWire(res)
	if err != nil {
		return err
	}
	resp, respBody, nonce, err := c.signedRequest(contract.MethodTaskResult, contract.PathTaskResult(c.st.NodeID, res.TaskID), body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return errorFromBody(resp.StatusCode, respBody)
	}
	var out contract.TaskResultResponse
	if err := contract.DecodeStrict(respBody, &out); err != nil {
		return fmt.Errorf("decode result response: %w", err)
	}
	if err := out.Validate(); err != nil {
		return fmt.Errorf("invalid result response: %w", err)
	}
	if err := verifyCentralResponse(resp, respBody, nonce, c.st.CentralKeys, time.Now().UnixMilli()); err != nil {
		return err
	}
	return nil
}

// processTasksOnce flushes any pending result upload from a previous failed
// attempt, polls once with wait_ms=0, answers every offered task and uploads
// its result. A task whose upload fails is kept in memory for retry and its
// result is already persisted in the state file, so a re-offer returns the
// stored result instead of re-executing the effect.
func (c *runCtx) processTasksOnce() error {
	if c.st.NodeID == "" {
		return fmt.Errorf("not enrolled")
	}
	if len(c.pending) > 0 {
		if err := c.flushPending(); err != nil {
			return err
		}
	}
	tasks, err := c.pollTasks(0)
	if err != nil {
		return err
	}
	var firstErr error
	for _, task := range tasks {
		res, ok := c.answerTask(task)
		if !ok {
			continue
		}
		if err := c.uploadTaskResult(res); err != nil {
			c.pending = append(c.pending, res)
			if firstErr == nil {
				firstErr = err
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return firstErr
}

func (c *runCtx) flushPending() error {
	for len(c.pending) > 0 {
		if err := c.uploadTaskResult(c.pending[0]); err != nil {
			return err
		}
		c.pending = c.pending[1:]
	}
	return nil
}

func (c *runCtx) verifyTaskSignature(task contract.Task) error {
	for _, k := range c.st.CentralKeys {
		if k.KeyID != task.CentralKeyID {
			continue
		}
		pub, err := contract.DecodePublicKey(k.PublicKey)
		if err != nil {
			return err
		}
		if contract.KeyIDFromPublicKey(pub) != k.KeyID {
			return fmt.Errorf("central key id mismatch")
		}
		if !task.Verify(pub) {
			return fmt.Errorf("invalid task signature")
		}
		return nil
	}
	return fmt.Errorf("task signed by unknown central key %s", task.CentralKeyID)
}

func (c *runCtx) capabilityEnabled(taskType string, version int) bool {
	for _, cap := range c.caps {
		if cap.Type == taskType && cap.Version == version {
			return true
		}
	}
	return false
}

func (c *runCtx) answerTask(task contract.Task) (contract.TaskResult, bool) {
	if !contract.ValidTaskID(task.TaskID) {
		fmt.Fprintf(os.Stderr, "simnode: dropping task with invalid task_id\n")
		return contract.TaskResult{}, false
	}
	if err := c.verifyTaskSignature(task); err != nil {
		fmt.Fprintf(os.Stderr, "simnode: dropping task %s: %v\n", task.TaskID, err)
		return contract.TaskResult{}, false
	}
	// A re-offered task returns the stored terminal result without re-running
	// the effect.
	if raw, ok := c.st.TaskResults[task.TaskID]; ok {
		var stored contract.TaskResult
		if err := contract.DecodeStrict(raw, &stored); err == nil {
			return stored, true
		}
	}
	now := time.Now().UnixMilli()
	started := now
	res := c.executeTask(task, started, now)
	raw, err := contract.MarshalWire(res)
	if err != nil {
		return contract.TaskResult{}, false
	}
	if c.st.TaskResults == nil {
		c.st.TaskResults = make(map[string]json.RawMessage)
	}
	c.st.TaskResults[task.TaskID] = raw
	if err := saveState(c.statePath, c.st); err != nil {
		fmt.Fprintf(os.Stderr, "simnode: saving state: %v\n", err)
	}
	return res, true
}

func (c *runCtx) executeTask(task contract.Task, startedMS, finishedMS int64) contract.TaskResult {
	reject := func(code contract.ErrorCode) contract.TaskResult {
		return contract.TaskResult{
			TaskID: task.TaskID, Status: contract.ResultRejected, ErrorCode: string(code),
			Message: "task rejected", StartedAtMS: &startedMS, FinishedAtMS: finishedMS,
		}
	}
	fail := func(code contract.ErrorCode, msg string) contract.TaskResult {
		return contract.TaskResult{
			TaskID: task.TaskID, Status: contract.ResultFailed, ErrorCode: string(code),
			Message: msg, StartedAtMS: &startedMS, FinishedAtMS: finishedMS,
		}
	}
	if err := task.Validate(); err != nil {
		code := contract.ErrorCodeOf(err)
		switch code {
		case contract.CodeTaskUnknownType, contract.CodeTaskUnsupportedVersion, contract.CodeTaskArgsInvalid:
		default:
			code = contract.CodeTaskArgsInvalid
		}
		return reject(code)
	}
	if eval.TaskExpired(task, finishedMS) {
		return reject(contract.CodeTaskExpired)
	}
	if !c.capabilityEnabled(task.Type, task.Version) {
		return reject(contract.CodeTaskCapabilityMissing)
	}
	switch task.Type {
	case contract.TaskReconcileNow:
		data, _ := contract.MarshalWire(contract.ReconcileNowResult{Coalesced: false})
		res := contract.TaskResult{
			TaskID: task.TaskID, Status: contract.ResultSucceeded,
			StartedAtMS: &startedMS, FinishedAtMS: finishedMS, Data: data,
		}
		if err := contract.ValidateTaskResult(task.Type, task.Version, res, contract.MaxResultBytes); err != nil {
			return fail(contract.CodeInternalError, "invalid simulated result")
		}
		return res
	case contract.TaskConfigPatch:
		var args struct {
			IfRevision *uint64 `json:"if_revision,omitempty"`
		}
		if err := contract.DecodeStrict(task.Args, &args); err != nil {
			return reject(contract.CodeTaskArgsInvalid)
		}
		if args.IfRevision != nil && *args.IfRevision != c.st.ConfigRevision {
			return reject(contract.CodeRevisionConflict)
		}
		// The simulator does not edit a real scout.toml; it just advances the
		// revision it reports in heartbeats (enough to exercise the protocol).
		c.st.ConfigRevision++
		if err := saveState(c.statePath, c.st); err != nil {
			return fail(contract.CodeConfigWriteFailed, "cannot persist simulated revision")
		}
		data, _ := contract.MarshalWire(contract.ConfigPatchResult{Revision: c.st.ConfigRevision})
		res := contract.TaskResult{
			TaskID: task.TaskID, Status: contract.ResultSucceeded,
			StartedAtMS: &startedMS, FinishedAtMS: finishedMS, Data: data,
		}
		if err := contract.ValidateTaskResult(task.Type, task.Version, res, contract.MaxResultBytes); err != nil {
			return fail(contract.CodeInternalError, "invalid simulated result")
		}
		return res
	default:
		return reject(contract.CodeTaskUnknownType)
	}
}
