package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mirlum/scout-contract/contract"
)

func TestTaskResultPersistsAndRetriesWithoutReexecution(t *testing.T) {
	var failUpload atomic.Bool
	var executions int32
	now := time.UnixMilli(1767225600000)
	e := setupRunnerFull(t, func(o *RunnerOptions) {
		o.Capabilities = func() []contract.TaskCapability {
			return []contract.TaskCapability{{Type: contract.TaskReconcileNow, Version: 1}}
		}
		o.ExecuteTask = func(ctx context.Context, task contract.Task) contract.TaskResult {
			atomic.AddInt32(&executions, 1)
			return contract.TaskResult{TaskID: task.TaskID, Status: contract.ResultSucceeded, Data: json.RawMessage(`{"coalesced":false}`)}
		}
	}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/result") && failUpload.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx := context.Background()
	if _, err := e.sim.QueueTask("task_retry", contract.TaskReconcileNow, 1, json.RawMessage(`{}`), now.UnixMilli(), now.UnixMilli()+60_000); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.PollTasksOnce(ctx); err != nil {
		t.Fatal(err)
	}
	failUpload.Store(true)
	if err := e.runner.RunTasksOnce(ctx); err == nil {
		t.Fatal("RunTasksOnce succeeded while the result endpoint returned 503")
	}
	if got := atomic.LoadInt32(&executions); got != 1 {
		t.Fatalf("executions = %d, want 1", got)
	}
	// Result is persisted locally and still pending upload; a retry must only
	// re-upload it, not re-execute the task.
	up, err := e.store.UnuploadedResults(ctx, 10)
	if err != nil || len(up) != 1 || up[0].TaskID != "task_retry" {
		t.Fatalf("pending results = %+v (%v), want task_retry", up, err)
	}
	if _, ok := e.sim.TaskResult("task_retry"); ok {
		t.Fatal("central received the result while the endpoint was failing")
	}
	failUpload.Store(false)
	if err := e.runner.RunTasksOnce(ctx); err != nil {
		t.Fatalf("retry RunTasksOnce: %v", err)
	}
	if got := atomic.LoadInt32(&executions); got != 1 {
		t.Fatalf("executions after retry = %d, want 1 (no re-execution)", got)
	}
	if res, ok := e.sim.TaskResult("task_retry"); !ok || res.Status != contract.ResultSucceeded {
		t.Fatalf("central result after retry = %+v (%v)", res, ok)
	}
	up, _ = e.store.UnuploadedResults(ctx, 10)
	if len(up) != 0 {
		t.Fatalf("pending results after retry = %+v, want none", up)
	}
}

func TestTaskNetworkCanary(t *testing.T) {
	const sentinel = "CANARY-TASK-SECRET-91bf"
	now := time.UnixMilli(1767225600000)
	var mu sync.Mutex
	var captured []string
	e := setupRunnerFull(t, func(o *RunnerOptions) {
		o.Capabilities = func() []contract.TaskCapability {
			return []contract.TaskCapability{{Type: contract.TaskReconcileNow, Version: 1}}
		}
		o.ExecuteTask = func(ctx context.Context, task contract.Task) contract.TaskResult {
			return contract.TaskResult{TaskID: task.TaskID, Status: contract.ResultSucceeded, Data: json.RawMessage(`{"coalesced":true}`)}
		}
	}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			mu.Lock()
			captured = append(captured, r.Method+" "+r.URL.Path+"\n"+string(body))
			mu.Unlock()
			next.ServeHTTP(w, r)
		})
	})
	// Plant local secrets in the datadir area; none may appear in the bytes
	// exchanged for task poll / result upload.
	plant := filepath.Join(t.TempDir(), "conversation.jsonl")
	if err := os.WriteFile(plant, []byte(`{"content":"`+sentinel+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := e.sim.QueueTask("task_canary", contract.TaskReconcileNow, 1, json.RawMessage(`{}`), now.UnixMilli(), now.UnixMilli()+60_000); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.PollTasksOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.RunTasksOnce(ctx); err != nil {
		t.Fatal(err)
	}
	res, ok := e.sim.TaskResult("task_canary")
	if !ok || res.Status != contract.ResultSucceeded {
		t.Fatalf("task result = %+v (%v)", res, ok)
	}
	mu.Lock()
	defer mu.Unlock()
	seed := e.identity.SeedHex()
	sawTaskPoll, sawResult := false, false
	for _, req := range captured {
		if strings.Contains(req, "/tasks/poll") {
			sawTaskPoll = true
		}
		if strings.Contains(req, "/tasks/task_canary/result") {
			sawResult = true
			if !strings.Contains(req, string(res.Status)) {
				t.Errorf("result upload body missing the result status: %s", req)
			}
		}
		for _, secret := range []string{sentinel, seed} {
			if strings.Contains(req, secret) {
				t.Errorf("task network request leaks secret %q: %s", secret, req)
			}
		}
	}
	if !sawTaskPoll || !sawResult {
		t.Fatalf("captured requests missing poll/result (poll=%v result=%v)", sawTaskPoll, sawResult)
	}
}

func TestTaskPollExecuteUploadAndDuplicateDelivery(t *testing.T) {
	var executions int32
	now := time.UnixMilli(1767225600000)
	e := setupRunnerWith(t, func(o *RunnerOptions) {
		o.Capabilities = func() []contract.TaskCapability {
			return []contract.TaskCapability{{Type: contract.TaskReconcileNow, Version: 1}}
		}
		o.ConfigRevision = func() uint64 { return 7 }
		o.ExecuteTask = func(ctx context.Context, task contract.Task) contract.TaskResult {
			atomic.AddInt32(&executions, 1)
			data, _ := json.Marshal(contract.ReconcileNowResult{Coalesced: true})
			return contract.TaskResult{TaskID: task.TaskID, Status: contract.ResultSucceeded, Data: data}
		}
	})
	ctx := context.Background()
	if _, err := e.sim.QueueTask("task_1", contract.TaskReconcileNow, 1, json.RawMessage(`{}`), now.UnixMilli(), now.UnixMilli()+60_000); err != nil {
		t.Fatal(err)
	}

	// Heartbeat advertises the callback capabilities and revision.
	if err := e.runner.HeartbeatOnce(ctx); err != nil {
		t.Fatalf("HeartbeatOnce: %v", err)
	}
	hb, ok := e.sim.LastHeartbeat(e.state.NodeID)
	if !ok {
		t.Fatal("simulator did not record the heartbeat")
	}
	if len(hb.Capabilities) != 1 || hb.Capabilities[0].Type != contract.TaskReconcileNow || hb.ConfigRevision != 7 {
		t.Fatalf("heartbeat capabilities/revision = %+v / %d", hb.Capabilities, hb.ConfigRevision)
	}

	if err := e.runner.PollTasksOnce(ctx); err != nil {
		t.Fatalf("PollTasksOnce: %v", err)
	}
	if err := e.runner.RunTasksOnce(ctx); err != nil {
		t.Fatalf("RunTasksOnce: %v", err)
	}
	if got := atomic.LoadInt32(&executions); got != 1 {
		t.Fatalf("executions = %d, want 1", got)
	}
	res, ok := e.sim.TaskResult("task_1")
	if !ok || res.Status != contract.ResultSucceeded || res.ErrorCode != "" {
		t.Fatalf("central result = %+v (%v), want succeeded", res, ok)
	}
	var data contract.ReconcileNowResult
	if err := json.Unmarshal(res.Data, &data); err != nil || !data.Coalesced {
		t.Fatalf("result data = %s (%v), want coalesced=true", res.Data, err)
	}
	if res.StartedAtMS == nil || res.FinishedAtMS < *res.StartedAtMS {
		t.Fatalf("result times invalid: %+v", res)
	}
	up, err := e.store.UnuploadedResults(ctx, 10)
	if err != nil || len(up) != 0 {
		t.Fatalf("unuploaded results = %+v (%v), want none", up, err)
	}

	// Duplicate delivery of the terminal task returns the stored result and
	// does not execute again.
	if err := e.sim.ReofferTask("task_1"); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.PollTasksOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.RunTasksOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&executions); got != 1 {
		t.Fatalf("executions after duplicate = %d, want 1", got)
	}
	up, _ = e.store.UnuploadedResults(ctx, 10)
	if len(up) != 0 {
		t.Fatalf("duplicate result still unuploaded: %+v", up)
	}
}

func TestTaskRejectedAtPollWithoutExecution(t *testing.T) {
	var executions int32
	now := time.UnixMilli(1767225600000)
	e := setupRunnerWith(t, func(o *RunnerOptions) {
		o.Capabilities = func() []contract.TaskCapability { return nil } // allowlist empty
		o.ExecuteTask = func(ctx context.Context, task contract.Task) contract.TaskResult {
			atomic.AddInt32(&executions, 1)
			return contract.TaskResult{TaskID: task.TaskID, Status: contract.ResultSucceeded, Data: json.RawMessage(`{"coalesced":true}`)}
		}
	})
	ctx := context.Background()

	// Expired task (issued in the past, expires before now).
	if _, err := e.sim.QueueTask("task_exp", contract.TaskReconcileNow, 1, json.RawMessage(`{}`), now.UnixMilli()-60_000, now.UnixMilli()-1); err != nil {
		t.Fatal(err)
	}
	// Valid task while the capability allowlist is empty.
	if _, err := e.sim.QueueTask("task_cap", contract.TaskReconcileNow, 1, json.RawMessage(`{}`), now.UnixMilli(), now.UnixMilli()+60_000); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.PollTasksOnce(ctx); err != nil {
		t.Fatalf("PollTasksOnce: %v", err)
	}
	if err := e.runner.RunTasksOnce(ctx); err != nil {
		t.Fatalf("RunTasksOnce: %v", err)
	}
	if got := atomic.LoadInt32(&executions); got != 0 {
		t.Fatalf("executions = %d, want 0 for rejected tasks", got)
	}
	res, ok := e.sim.TaskResult("task_cap")
	if !ok || res.Status != contract.ResultRejected || res.ErrorCode != string(contract.CodeTaskCapabilityMissing) {
		t.Fatalf("capability-disabled result = %+v (%v), want rejected task_capability_missing", res, ok)
	}
	res, ok = e.sim.TaskResult("task_exp")
	if !ok || res.Status != contract.ResultRejected || res.ErrorCode != string(contract.CodeTaskExpired) {
		t.Fatalf("expired result = %+v (%v), want rejected task_expired", res, ok)
	}
}

func TestVerifyTaskRejectsTamperedTask(t *testing.T) {
	now := time.UnixMilli(1767225600000)
	e := setupRunner(t)
	task, err := e.sim.QueueTask("task_sig", contract.TaskReconcileNow, 1, json.RawMessage(`{}`), now.UnixMilli(), now.UnixMilli()+60_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTask(e.state, task); err != nil {
		t.Fatalf("valid task signature rejected: %v", err)
	}
	tampered := task
	tampered.Args = json.RawMessage(`{"evil":true}`)
	if _, err := VerifyTask(e.state, tampered); err == nil {
		t.Fatal("tampered task accepted by VerifyTask")
	}
	other, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	st2 := e.state
	st2.CentralKeys = []contract.CentralKey{{KeyID: other.KeyID, PublicKey: contract.EncodePublicKey(other.PublicKey)}}
	if _, err := VerifyTask(st2, task); err == nil {
		t.Fatal("task verified with a different central key")
	}
}

func TestTaskResultConflictStopsRetry(t *testing.T) {
	var executions int32
	now := time.UnixMilli(1767225600000)
	e := setupRunnerWith(t, func(o *RunnerOptions) {
		o.Capabilities = func() []contract.TaskCapability {
			return []contract.TaskCapability{{Type: contract.TaskReconcileNow, Version: 1}}
		}
		o.ExecuteTask = func(ctx context.Context, task contract.Task) contract.TaskResult {
			atomic.AddInt32(&executions, 1)
			return contract.TaskResult{TaskID: task.TaskID, Status: contract.ResultSucceeded, Data: json.RawMessage(`{"coalesced":false}`)}
		}
	})
	ctx := context.Background()
	if _, err := e.sim.QueueTask("task_conflict", contract.TaskReconcileNow, 1, json.RawMessage(`{}`), now.UnixMilli(), now.UnixMilli()+60_000); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.PollTasksOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.RunTasksOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Corrupt the stored result into a different VALID result and mark it
	// pending upload again; the central answers 409 and the node gives up
	// without re-executing or looping.
	other, _ := contract.MarshalWire(contract.TaskResult{
		TaskID: "task_conflict", Status: contract.ResultSucceeded, FinishedAtMS: now.UnixMilli(), Data: json.RawMessage(`{"coalesced":true}`),
	})
	if _, err := e.store.DB().Exec(`UPDATE task_inbox SET result_json = ?, uploaded_at_ms = NULL WHERE task_id = 'task_conflict'`, string(other)); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.RunTasksOnce(ctx); err != nil {
		t.Fatalf("RunTasksOnce after 409: %v", err)
	}
	if got := atomic.LoadInt32(&executions); got != 1 {
		t.Fatalf("executions = %d, want 1", got)
	}
	up, _ := e.store.UnuploadedResults(ctx, 10)
	if len(up) != 0 {
		t.Fatalf("result still pending after 409: %+v", up)
	}
	res, _ := e.sim.TaskResult("task_conflict")
	var d contract.ReconcileNowResult
	_ = json.Unmarshal(res.Data, &d)
	if d.Coalesced {
		t.Fatalf("simulator result was overwritten by the conflicting upload: %+v", res)
	}
}

func TestRunnerStopsWhenNotEnrolled(t *testing.T) {
	e := setupRunnerWith(t, func(o *RunnerOptions) {
		o.StillEnrolled = func() bool { return false }
	})
	ctx := context.Background()
	if err := e.runner.HeartbeatOnce(ctx); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("HeartbeatOnce = %v, want ErrNotEnrolled", err)
	}
	if err := e.runner.SyncOutboxOnce(ctx); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("SyncOutboxOnce = %v, want ErrNotEnrolled", err)
	}
	if err := e.runner.PollTasksOnce(ctx); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("PollTasksOnce = %v, want ErrNotEnrolled", err)
	}
	if err := e.runner.RunTasksOnce(ctx); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("RunTasksOnce = %v, want ErrNotEnrolled", err)
	}
	if got := e.sim.HeartbeatCount(e.state.NodeID); got != 0 {
		t.Fatalf("heartbeats sent after leaving = %d, want 0", got)
	}
}

func TestTaskPollEmptyAndNoAllowlist(t *testing.T) {
	e := setupRunner(t)
	ctx := context.Background()
	if err := e.runner.PollTasksOnce(ctx); err != nil {
		t.Fatalf("empty poll: %v", err)
	}
	if rows, _ := e.store.RunnableTasks(ctx, 10); len(rows) != 0 {
		t.Fatalf("empty poll created inbox rows: %+v", rows)
	}
}
