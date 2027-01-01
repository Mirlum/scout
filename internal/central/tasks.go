package central

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/mirlum/scout-contract/contract"
	"github.com/mirlum/scout-contract/eval"

	"github.com/mirlum/scout/internal/store"
)

const maxTasksPerTick = 16

func (r *Runner) signalTasks() {
	select {
	case r.taskWake <- struct{}{}:
	default:
	}
}

func (r *Runner) capabilities() []contract.TaskCapability {
	if r.capabilitiesFn == nil {
		return nil
	}
	return r.capabilitiesFn()
}

func (r *Runner) capabilityMap() map[string]map[int]bool {
	caps := r.capabilities()
	out := make(map[string]map[int]bool, len(caps))
	for _, c := range caps {
		if out[c.Type] == nil {
			out[c.Type] = make(map[int]bool)
		}
		out[c.Type][c.Version] = true
	}
	return out
}

func capabilityEnabled(caps map[string]map[int]bool, taskType string, version int) bool {
	vs, ok := caps[taskType]
	return ok && vs[version]
}

func rejectionCodeForValidate(err error) contract.ErrorCode {
	switch contract.ErrorCodeOf(err) {
	case contract.CodeTaskUnknownType:
		return contract.CodeTaskUnknownType
	case contract.CodeTaskUnsupportedVersion:
		return contract.CodeTaskUnsupportedVersion
	case contract.CodeTaskArgsInvalid:
		return contract.CodeTaskArgsInvalid
	default:
		return contract.CodeTaskArgsInvalid
	}
}

func rejectedResult(taskID string, code contract.ErrorCode, nowMS int64) contract.TaskResult {
	return contract.TaskResult{
		TaskID: taskID, Status: contract.ResultRejected, ErrorCode: string(code),
		Message: "task rejected", FinishedAtMS: nowMS,
	}
}

func failedResult(taskID string, code contract.ErrorCode, msg string, startedMS, finishedMS int64) contract.TaskResult {
	return contract.TaskResult{
		TaskID: taskID, Status: contract.ResultFailed, ErrorCode: string(code),
		Message: msg, StartedAtMS: &startedMS, FinishedAtMS: finishedMS,
	}
}

// PollTasksOnce performs one signed long-poll and ingests the returned tasks:
// invalid signatures are dropped with no effect; valid tasks that are expired,
// disabled, unknown or have invalid arguments are persisted as terminal
// rejected results (so the central receives the rejection); the rest are
// persisted in the inbox as received and wake the task worker.
func (r *Runner) PollTasksOnce(ctx context.Context) error {
	if !r.enrolled() {
		return ErrNotEnrolled
	}
	st := r.stateSnapshot()
	tasks, err := r.client.PollTasks(ctx, st, r.instanceID, r.taskPollWaitMS)
	if err != nil {
		return err
	}
	if !r.enrolled() {
		return ErrNotEnrolled
	}
	if len(tasks) == 0 {
		return nil
	}
	now := r.nowMS()
	caps := r.capabilityMap()
	wake := false
	for _, task := range tasks {
		if !contract.ValidTaskID(task.TaskID) {
			r.log.Warn("central: dropping task with an invalid task_id")
			continue
		}
		if _, err := VerifyTask(st, task); err != nil {
			r.log.Warn("central: dropping task with invalid signature", "task_id", task.TaskID, "err", err.Error())
			continue
		}
		queued, err := r.ingestTask(ctx, task, caps, now)
		if err != nil {
			r.log.Error("central: persisting task failed", "task_id", task.TaskID, "err", err.Error())
			continue
		}
		if queued {
			wake = true
		}
	}
	if wake {
		r.signalTasks()
	}
	return nil
}

func (r *Runner) ingestTask(ctx context.Context, task contract.Task, caps map[string]map[int]bool, nowMS int64) (bool, error) {
	row := store.TaskRow{
		TaskID: task.TaskID, Type: task.Type, Version: task.Version, Args: string(task.Args),
		IssuedAtMS: task.IssuedAtMS, ExpiresAtMS: task.ExpiresAtMS,
		CentralKeyID: task.CentralKeyID, Signature: task.Signature,
		State: store.TaskStateReceived, ReceivedAtMS: nowMS,
	}
	if err := task.Validate(); err != nil {
		return r.persistRejectedTask(ctx, row, rejectionCodeForValidate(err), nowMS)
	}
	if eval.TaskExpired(task, nowMS) {
		return r.persistRejectedTask(ctx, row, contract.CodeTaskExpired, nowMS)
	}
	if !capabilityEnabled(caps, task.Type, task.Version) {
		return r.persistRejectedTask(ctx, row, contract.CodeTaskCapabilityMissing, nowMS)
	}
	existing, err := r.store.EnsureTask(ctx, row, nowMS)
	if err != nil {
		return false, err
	}
	if existing == nil {
		return true, nil
	}
	// Duplicate delivery: if it is already terminal, EnsureTask re-marked the
	// stored result for upload; wake the worker so it is returned again.
	if existing.State == store.TaskStateDone || existing.State == store.TaskStateRejected {
		return true, nil
	}
	return false, nil
}

func (r *Runner) persistRejectedTask(ctx context.Context, row store.TaskRow, code contract.ErrorCode, nowMS int64) (bool, error) {
	res := rejectedResult(row.TaskID, code, nowMS)
	raw, err := contract.MarshalWire(res)
	if err != nil {
		return false, err
	}
	row.State = store.TaskStateRejected
	row.ResultJSON = string(raw)
	row.FinishedAtMS = &nowMS
	existing, err := r.store.EnsureTask(ctx, row, nowMS)
	if err != nil {
		return false, err
	}
	return existing == nil, nil
}

// RunTasksOnce executes the currently runnable tasks (a small batch, possibly
// in parallel so concurrent reconcile_now requests can coalesce in the
// executor) and then uploads every pending stored result until none remain or
// a retryable upload error occurs.
func (r *Runner) RunTasksOnce(ctx context.Context) error {
	if !r.enrolled() {
		return ErrNotEnrolled
	}
	rows, err := r.store.RunnableTasks(ctx, maxTasksPerTick)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		var wg sync.WaitGroup
		for _, row := range rows {
			row := row
			if err := r.store.MarkTaskExecuting(ctx, row.TaskID, r.nowMS()); err != nil {
				return err
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.executeTaskRow(ctx, row)
			}()
		}
		wg.Wait()
	}
	for {
		ups, err := r.store.UnuploadedResults(ctx, maxTasksPerTick)
		if err != nil {
			return err
		}
		if len(ups) == 0 {
			return nil
		}
		for _, row := range ups {
			if err := r.uploadResultRow(ctx, row); err != nil {
				return err
			}
		}
	}
}

func (r *Runner) executeTaskRow(ctx context.Context, row store.TaskRow) {
	started := r.nowMS()
	task := contract.Task{
		TaskID: row.TaskID, Type: row.Type, Version: row.Version, Args: json.RawMessage(row.Args),
		IssuedAtMS: row.IssuedAtMS, ExpiresAtMS: row.ExpiresAtMS,
		CentralKeyID: row.CentralKeyID, Signature: row.Signature,
	}
	caps := r.capabilityMap()
	var res contract.TaskResult
	switch {
	case eval.TaskExpired(task, started):
		res = rejectedResult(task.TaskID, contract.CodeTaskExpired, started)
	case !capabilityEnabled(caps, task.Type, task.Version):
		res = rejectedResult(task.TaskID, contract.CodeTaskCapabilityMissing, started)
	default:
		if err := contract.ValidateTaskArgs(task.Type, task.Version, task.Args); err != nil {
			res = rejectedResult(task.TaskID, rejectionCodeForValidate(err), started)
		} else if r.executeTask == nil {
			res = failedResult(task.TaskID, contract.CodeInternalError, "no task executor", started, started)
		} else {
			res = r.executeTask(ctx, task)
		}
	}
	finished := r.nowMS()
	res.TaskID = row.TaskID
	res.StartedAtMS = &started
	res.FinishedAtMS = finished
	st := r.stateSnapshot()
	if err := contract.ValidateTaskResult(task.Type, task.Version, res, st.Limits.MaxResultBytes); err != nil {
		r.log.Warn("central: executor produced an invalid task result", "task_id", row.TaskID, "err", err.Error())
		res = failedResult(row.TaskID, contract.CodeInternalError, "invalid task result", started, finished)
	}
	raw, err := contract.MarshalWire(res)
	if err != nil {
		r.log.Error("central: encoding task result failed", "task_id", row.TaskID, "err", err.Error())
		return
	}
	state := store.TaskStateRejected
	if res.Status == contract.ResultSucceeded {
		state = store.TaskStateDone
	}
	if err := r.store.CompleteTask(ctx, row.TaskID, state, string(raw), finished); err != nil {
		r.log.Error("central: persisting task result failed", "task_id", row.TaskID, "err", err.Error())
	}
}

func (r *Runner) uploadResultRow(ctx context.Context, row store.TaskRow) error {
	var res contract.TaskResult
	if err := contract.DecodeStrict([]byte(row.ResultJSON), &res); err != nil {
		r.log.Error("central: stored task result is invalid; dropping upload", "task_id", row.TaskID, "err", err.Error())
		return r.store.MarkTaskUploaded(ctx, row.TaskID, r.nowMS())
	}
	st := r.stateSnapshot()
	if _, err := r.client.UploadTaskResult(ctx, st, r.instanceID, row.TaskID, res); err != nil {
		if isPermanentUploadError(err) {
			r.log.Warn("central: task result upload permanently rejected; giving up", "task_id", row.TaskID, "err", err.Error())
			return r.store.MarkTaskUploaded(ctx, row.TaskID, r.nowMS())
		}
		return err
	}
	return r.store.MarkTaskUploaded(ctx, row.TaskID, r.nowMS())
}

func isPermanentUploadError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode == 409 {
		return true
	}
	if apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 && apiErr.StatusCode != 408 && apiErr.StatusCode != 429 && !apiErr.Retryable {
		return true
	}
	return false
}

func (r *Runner) taskWorkerLoop(ctx context.Context) {
	failures := 0
	for {
		if ctx.Err() != nil {
			return
		}
		err := r.RunTasksOnce(ctx)
		wait := r.taskWorkerInterval
		if errors.Is(err, ErrNotEnrolled) {
			r.log.Info("central: task worker stopped: node is no longer enrolled")
			return
		}
		if err != nil && ctx.Err() == nil {
			if fatalSyncError(err) {
				r.log.Warn("central: task worker stopped by a fatal contract error", "err", err.Error())
				return
			}
			failures++
			wait = backoffWait(r.taskWorkerInterval, failures, r.outboxRetryMax)
			r.log.Debug("central: task worker failed; backing off", "err", err.Error(), "wait", wait.String())
		} else {
			failures = 0
		}
		timer := time.NewTimer(jitterWait(wait))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.taskWake:
			timer.Stop()
		case <-timer.C:
		}
	}
}
