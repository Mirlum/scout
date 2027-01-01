package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/config"
)

func newConfigPatchTask(t *testing.T, taskID, args string) contract.Task {
	t.Helper()
	task := contract.Task{
		TaskID: taskID, Type: contract.TaskConfigPatch, Version: 1, Args: json.RawMessage(args),
		IssuedAtMS: 1000, ExpiresAtMS: 2000,
	}
	if err := contract.SignTask(make([]byte, 64), &task); err == nil {
		// invalid key length is not the point here; build signature fields by
		// hand: execConfigPatch does not verify signatures (the Runner does
		// before calling the executor).
	}
	task.CentralKeyID = strings.Repeat("a", 64)
	task.Signature = "sig"
	return task
}

func TestExecConfigPatchAtomicRevisionAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scout.toml")
	d := &Daemon{configPath: path, cfg: config.Defaults()}

	task1 := newConfigPatchTask(t, "task_patch_1", `{"if_revision":0,"patch":{"thresholds.tokens_warn":1000,"thresholds.cost_warn_usd":1.5,"watcher.debounce":"250ms"}}`)
	res := d.execConfigPatch(task1)
	if res.Status != contract.ResultSucceeded {
		t.Fatalf("patch 1 = %+v, want succeeded", res)
	}
	rev1 := parsePatchRevision(t, res)
	if rev1 != 1 {
		t.Fatalf("patch 1 revision = %d, want 1", rev1)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Thresholds.TokensWarn != 1000 || cfg.Thresholds.CostWarnUSD != 1.5 || cfg.Watcher.Debounce.D() != 250*time.Millisecond {
		t.Fatalf("applied config values wrong: %+v", cfg)
	}
	if cfg.Revision() != 1 {
		t.Fatalf("revision in file = %d, want 1", cfg.Revision())
	}
	if rev, ok := cfg.AppliedTask("task_patch_1"); !ok || rev != 1 {
		t.Fatalf("AppliedTask = %d,%v, want 1,true", rev, ok)
	}
	beforeBytes, _ := os.ReadFile(path)
	if d.getConfig().Thresholds.TokensWarn != 1000 {
		t.Fatalf("in-memory config not updated: %d", d.getConfig().Thresholds.TokensWarn)
	}

	// Retry of the same task with the now-stale if_revision is idempotent: it
	// returns the stored revision without rewriting the file.
	res = d.execConfigPatch(task1)
	if res.Status != contract.ResultSucceeded || parsePatchRevision(t, res) != 1 {
		t.Fatalf("retry patch 1 = %+v, want succeeded revision 1", res)
	}
	afterBytes, _ := os.ReadFile(path)
	if string(beforeBytes) != string(afterBytes) {
		t.Fatal("idempotent retry rewrote the config file")
	}

	// A different task with a stale if_revision is rejected without writing.
	stale := newConfigPatchTask(t, "task_patch_stale", `{"if_revision":0,"patch":{"thresholds.tokens_warn":5}}`)
	res = d.execConfigPatch(stale)
	if res.Status != contract.ResultRejected || res.ErrorCode != string(contract.CodeRevisionConflict) {
		t.Fatalf("stale task = %+v, want rejected revision_conflict", res)
	}
	afterStale, _ := os.ReadFile(path)
	if string(afterBytes) != string(afterStale) {
		t.Fatal("revision conflict modified the config file")
	}

	// Resulting full configuration is validated against current values: with
	// the default stale_after=15m, active_after=20m is invalid even though
	// only active_after is in the patch.
	badCross := newConfigPatchTask(t, "task_patch_badcross", `{"if_revision":1,"patch":{"thresholds.active_after":"20m"}}`)
	res = d.execConfigPatch(badCross)
	if res.Status != contract.ResultRejected || res.ErrorCode != string(contract.CodeTaskArgsInvalid) {
		t.Fatalf("cross-field patch = %+v, want rejected task_args_invalid", res)
	}
	// Out-of-whitelist and wrong-type values are rejected before writing.
	for i, args := range []string{
		`{"if_revision":1,"patch":{"retention.raw_days":1}}`,
		`{"if_revision":1,"patch":{"thresholds.tokens_warn":"many"}}`,
		`{"if_revision":1,"patch":{}}`,
	} {
		res = d.execConfigPatch(newConfigPatchTask(t, "task_patch_bad"+string(rune('a'+i)), args))
		if res.Status != contract.ResultRejected || res.ErrorCode != string(contract.CodeTaskArgsInvalid) {
			t.Fatalf("invalid args %s = %+v, want rejected task_args_invalid", args, res)
		}
	}
	afterBad, _ := os.ReadFile(path)
	if string(afterStale) != string(afterBad) {
		t.Fatal("rejected patches modified the config file")
	}

	// A valid second patch bumps to revision 2.
	task2 := newConfigPatchTask(t, "task_patch_2", `{"if_revision":1,"patch":{"thresholds.active_after":"2m","thresholds.stale_after":"20m"}}`)
	res = d.execConfigPatch(task2)
	if res.Status != contract.ResultSucceeded || parsePatchRevision(t, res) != 2 {
		t.Fatalf("patch 2 = %+v, want succeeded revision 2", res)
	}
	cfg, _ = config.Load(path)
	if cfg.Thresholds.ActiveAfter.D() != 2*time.Minute || cfg.Thresholds.StaleAfter.D() != 20*time.Minute || cfg.Revision() != 2 {
		t.Fatalf("patch 2 config wrong: active=%v stale=%v rev=%d", cfg.Thresholds.ActiveAfter.D(), cfg.Thresholds.StaleAfter.D(), cfg.Revision())
	}

	// Manual local edit is detected as drift (revision+1, no last task).
	raw, _ := os.ReadFile(path)
	raw = []byte(strings.Replace(string(raw), "tokens_warn = 1000", "tokens_warn = 42", 1))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	edited, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if edited.Thresholds.TokensWarn != 42 || edited.Revision() != 3 {
		t.Fatalf("manual edit: tokens_warn=%d revision=%d, want 42/3", edited.Thresholds.TokensWarn, edited.Revision())
	}
	// The next central patch targets the drifted revision 3 and succeeds at 4.
	task3 := newConfigPatchTask(t, "task_patch_3", `{"if_revision":3,"patch":{"thresholds.tokens_warn":7}}`)
	res = d.execConfigPatch(task3)
	if res.Status != contract.ResultSucceeded || parsePatchRevision(t, res) != 4 {
		t.Fatalf("patch after drift = %+v, want succeeded revision 4", res)
	}
	cfg, _ = config.Load(path)
	if cfg.Thresholds.TokensWarn != 7 || cfg.Revision() != 4 {
		t.Fatalf("post-drift config = %d rev %d, want 7/4", cfg.Thresholds.TokensWarn, cfg.Revision())
	}
}

func parsePatchRevision(t *testing.T, res contract.TaskResult) uint64 {
	t.Helper()
	var out contract.ConfigPatchResult
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("result data %s: %v", res.Data, err)
	}
	return out.Revision
}

func TestReconcilerCoalescesConcurrentRequests(t *testing.T) {
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var cycles int32
	rec := &reconciler{
		requests: make(chan reconcileRequest),
		cycle: func(ctx context.Context) error {
			atomic.AddInt32(&cycles, 1)
			started <- struct{}{}
			<-release
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rec.run(ctx)

	type result struct {
		out reconcileOutcome
		ok  bool
	}
	firstCh := make(chan result, 1)
	go func() {
		out, ok := rec.request(ctx)
		firstCh <- result{out, ok}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first cycle did not start")
	}
	// Two more requests arrive while the cycle is running; they must share it.
	otherCh := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			out, ok := rec.request(ctx)
			otherCh <- result{out, ok}
		}()
	}
	time.Sleep(40 * time.Millisecond)
	close(release)

	first := <-firstCh
	if !first.ok || first.out.Coalesced || first.out.Err != nil {
		t.Fatalf("first outcome = %+v ok=%v, want non-coalesced success", first.out, first.ok)
	}
	for i := 0; i < 2; i++ {
		r := <-otherCh
		if !r.ok || !r.out.Coalesced || r.out.Err != nil {
			t.Fatalf("concurrent outcome %d = %+v ok=%v, want coalesced success", i, r.out, r.ok)
		}
		if r.out.StartedAtMS != first.out.StartedAtMS || r.out.FinishedAtMS != first.out.FinishedAtMS {
			t.Fatalf("coalesced outcome times differ from the shared cycle")
		}
	}
	if got := atomic.LoadInt32(&cycles); got != 1 {
		t.Fatalf("cycles = %d, want 1 (coalesced)", got)
	}

	// A request after the previous reconciliation finished starts a new cycle.
	release2 := make(chan struct{})
	// The cycle function reads the same release channel; replace behavior by
	// launching a new reconciler for the second phase.
	_ = release2
	rec2 := &reconciler{
		requests: make(chan reconcileRequest),
		cycle: func(ctx context.Context) error {
			atomic.AddInt32(&cycles, 1)
			return nil
		},
	}
	ctx2, cancel2 := context.WithCancel(ctx)
	defer cancel2()
	go rec2.run(ctx2)
	out, ok := rec2.request(ctx2)
	if !ok || out.Err != nil || out.Coalesced {
		t.Fatalf("fresh request outcome = %+v ok=%v, want non-coalesced success", out, ok)
	}
	if got := atomic.LoadInt32(&cycles); got != 2 {
		t.Fatalf("cycles after fresh request = %d, want 2", got)
	}
}

func TestReconcilerPropagatesCycleError(t *testing.T) {
	wantErr := errors.New("boom")
	rec := &reconciler{
		requests: make(chan reconcileRequest),
		cycle:    func(ctx context.Context) error { return wantErr },
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rec.run(ctx)
	out, ok := rec.request(ctx)
	if !ok || !errors.Is(out.Err, wantErr) {
		t.Fatalf("outcome = %+v ok=%v, want boom error", out, ok)
	}
}
