package central

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/store"
)

const runnerPayload = `{"agent_id":"opencode:proj:sess","ts":1767225540000,"estado":"OK","confidence":"measured","reason":"ok","attrs":{"x":1}}`

type runnerEnv struct {
	t        *testing.T
	now      time.Time
	store    *store.Store
	sim      *Simulator
	srv      *httptest.Server
	client   *Client
	identity Identity
	state    State
	instance string
	runner   *Runner
}

func setupRunner(t *testing.T) *runnerEnv {
	t.Helper()
	return setupRunnerWith(t, nil)
}

func setupRunnerWith(t *testing.T, mutate func(*RunnerOptions)) *runnerEnv {
	t.Helper()
	return setupRunnerFull(t, mutate, nil)
}

func setupRunnerFull(t *testing.T, mutate func(*RunnerOptions), wrap func(http.Handler) http.Handler) *runnerEnv {
	t.Helper()
	now := time.UnixMilli(1767225600000)
	sim, err := NewSimulator(SimulatorOptions{
		Token: "tok_runner", Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	var handler http.Handler = sim
	if wrap != nil {
		handler = wrap(handler)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	id, _, err := LoadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(srv.URL, id, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.Now = func() time.Time { return now }
	instance := testInstanceID(t)
	st, err := client.Enroll(context.Background(), EnrollOptions{
		Token: "tok_runner", InstanceID: instance, BinaryVersion: "1.21.0", SchemaVersion: store.SchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	buf, err := store.Open(t.TempDir()+"/buffer.db", store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = buf.Close() })

	dir := t.TempDir()
	if err := SaveState(dir, st); err != nil {
		t.Fatal(err)
	}
	opts := RunnerOptions{
		Store:             buf,
		Client:            client,
		State:             st,
		StateDir:          dir,
		InstanceID:        instance,
		BinaryVersion:     "1.21.0",
		SchemaVersion:     store.SchemaVersion,
		DaemonStartedAtMS: now.UnixMilli(),
		Now:               func() time.Time { return now },
	}
	if mutate != nil {
		mutate(&opts)
	}
	runner, err := NewRunner(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &runnerEnv{t: t, now: now, store: buf, sim: sim, srv: srv, client: client, identity: id, state: st, instance: instance, runner: runner}
}

func (e *runnerEnv) addOutbox(kind, payload string, readyAt int64) uint64 {
	e.t.Helper()
	res, err := e.store.DB().Exec(`INSERT INTO sync_outbox (kind, payload, ready_at) VALUES (?, ?, ?)`, kind, payload, readyAt)
	if err != nil {
		e.t.Fatalf("insert outbox: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		e.t.Fatal(err)
	}
	return uint64(id)
}

func (e *runnerEnv) summary() store.OutboxSummary {
	e.t.Helper()
	sum, err := e.store.OutboxSummary(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return sum
}

func TestRunnerOutboxPushAndDuplicateOnResend(t *testing.T) {
	e := setupRunner(t)
	ctx := context.Background()
	id1 := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-1000)
	id2 := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-500)

	if err := e.runner.SyncOutboxOnce(ctx); err != nil {
		t.Fatalf("SyncOutboxOnce: %v", err)
	}
	sum := e.summary()
	if sum.PendingCount != 0 || len(sum.Discarded) != 0 {
		t.Fatalf("summary after push = %+v, want nothing pending/discarded", sum)
	}
	for _, id := range []uint64{id1, id2} {
		res, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, id)
		if !ok || res.Status != contract.ItemStatusAccepted {
			t.Fatalf("central result for %d = %+v (%v), want accepted", id, res, ok)
		}
	}

	// Simulate a crash between the central accepting the item and the node
	// persisting the ack: the row becomes pending again and is resent.
	if _, err := e.store.DB().Exec(`UPDATE sync_outbox SET acked_at = NULL, ack_status = NULL WHERE outbox_id = ?`, id1); err != nil {
		t.Fatal(err)
	}
	if err := e.runner.SyncOutboxOnce(ctx); err != nil {
		t.Fatalf("resend SyncOutboxOnce: %v", err)
	}
	var status string
	if err := e.store.DB().QueryRow(`SELECT ack_status FROM sync_outbox WHERE outbox_id = ?`, id1).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != contract.ItemStatusDuplicate {
		t.Fatalf("ack_status after duplicate = %q, want duplicate", status)
	}
	if sum := e.summary(); sum.PendingCount != 0 {
		t.Fatalf("pending after duplicate = %d, want 0", sum.PendingCount)
	}
}

func TestRunnerOutboxPoisonItemDoesNotBlock(t *testing.T) {
	e := setupRunner(t)
	ctx := context.Background()
	good1 := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-1000)
	poison := e.addOutbox("mystery-kind", runnerPayload, e.now.UnixMilli()-900)
	good2 := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-800)
	if err := e.runner.SyncOutboxOnce(ctx); err != nil {
		t.Fatalf("SyncOutboxOnce: %v", err)
	}
	if sum := e.summary(); sum.PendingCount != 0 {
		t.Fatalf("pending = %d, want 0 (poison item must not block the rest)", sum.PendingCount)
	}
	pr, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, poison)
	if !ok || pr.Status != contract.ItemStatusRejected || pr.Retryable || pr.Code != contract.CodeUnknownKind {
		t.Fatalf("central result for poison = %+v (%v), want rejected unknown_kind", pr, ok)
	}
	for _, id := range []uint64{good1, good2} {
		r, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, id)
		if !ok || r.Status != contract.ItemStatusAccepted {
			t.Fatalf("central result for %d = %+v (%v), want accepted", id, r, ok)
		}
	}
	var status string
	if err := e.store.DB().QueryRow(`SELECT ack_status FROM sync_outbox WHERE outbox_id = ?`, poison).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "rejected_permanent" {
		t.Fatalf("poison ack_status = %q, want rejected_permanent", status)
	}
}

func TestRunnerOutboxRetryableStaysPending(t *testing.T) {
	e := setupRunner(t)
	ctx := context.Background()
	retry := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-1000)
	okID := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-900)
	e.sim.SetRetryableOutbox(retry, true)

	err := e.runner.SyncOutboxOnce(ctx)
	if !errors.Is(err, ErrRetryLater) {
		t.Fatalf("SyncOutboxOnce error = %v, want ErrRetryLater", err)
	}
	sum := e.summary()
	if sum.PendingCount != 1 || sum.OldestPendingID == nil || *sum.OldestPendingID != retry {
		t.Fatalf("summary = %+v, want only id %d pending", sum, retry)
	}
	if _, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, okID); !ok {
		t.Fatalf("valid item %d was not accepted alongside a retryable one", okID)
	}
	if _, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, retry); ok {
		t.Fatalf("retryable item must not be recorded as a terminal result")
	}

	e.sim.SetRetryableOutbox(retry, false)
	if err := e.runner.SyncOutboxOnce(ctx); err != nil {
		t.Fatalf("second SyncOutboxOnce: %v", err)
	}
	if sum := e.summary(); sum.PendingCount != 0 {
		t.Fatalf("pending after retry = %d, want 0", sum.PendingCount)
	}
	if r, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, retry); !ok || r.Status != contract.ItemStatusAccepted {
		t.Fatalf("retried item = %+v (%v), want accepted", r, ok)
	}
	var status string
	if err := e.store.DB().QueryRow(`SELECT ack_status FROM sync_outbox WHERE outbox_id = ?`, retry).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != contract.ItemStatusAccepted {
		t.Fatalf("retried ack_status = %q, want accepted", status)
	}
}

func TestRunnerDiscardsStaleItemAndHeartbeatAcksGap(t *testing.T) {
	e := setupRunner(t)
	ctx := context.Background()
	window := e.state.DedupeWindowMS
	if window <= 0 {
		t.Fatalf("state dedupe window = %d", window)
	}
	stale := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-window-1)
	fresh := e.addOutbox("sample", runnerPayload, e.now.UnixMilli()-1000)

	if err := e.runner.SyncOutboxOnce(ctx); err != nil {
		t.Fatalf("SyncOutboxOnce: %v", err)
	}
	// The stale item must never be sent (dedupe window rule); it becomes a
	// visible discarded range instead.
	if _, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, stale); ok {
		t.Fatal("stale item was sent to the central")
	}
	if r, ok := e.sim.OutboxResult(e.state.NodeID, e.instance, fresh); !ok || r.Status != contract.ItemStatusAccepted {
		t.Fatalf("fresh item = %+v (%v), want accepted", r, ok)
	}
	sum := e.summary()
	if sum.PendingCount != 0 || len(sum.Discarded) != 1 {
		t.Fatalf("summary = %+v, want 0 pending and 1 discarded range", sum)
	}
	g := sum.Discarded[0]
	if g.From != stale || g.To != stale || g.Reason != store.DiscardReasonRetention {
		t.Fatalf("gap = %+v, want [%d,%d] retention", g, stale, stale)
	}

	// The heartbeat reports the gap; the simulator acknowledges it; the ack
	// clears the local unacked range.
	if err := e.runner.HeartbeatOnce(ctx); err != nil {
		t.Fatalf("HeartbeatOnce: %v", err)
	}
	if sum := e.summary(); len(sum.Discarded) != 0 {
		t.Fatalf("gaps after heartbeat ack = %+v, want none", sum.Discarded)
	}
}

func TestRunnerHeartbeatUpdatesAndPreservesState(t *testing.T) {
	e := setupRunner(t)
	ctx := context.Background()
	if err := e.runner.HeartbeatOnce(ctx); err != nil {
		t.Fatalf("HeartbeatOnce: %v", err)
	}
	// A heartbeat without any data is valid and leaves state untouched.
	if sum := e.summary(); sum.PendingCount != 0 || len(sum.Discarded) != 0 {
		t.Fatalf("summary = %+v, want empty", sum)
	}
	var gapCount int
	if err := e.store.DB().QueryRow(`SELECT count(*) FROM outbox_gaps WHERE acked_at IS NULL`).Scan(&gapCount); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	if gapCount != 0 {
		t.Fatalf("unacked gaps = %d, want 0", gapCount)
	}
}

func TestPackOutboxRespectsLimits(t *testing.T) {
	rows := []store.OutboxRow{
		{OutboxID: 1, Kind: "sample", Payload: runnerPayload},
		{OutboxID: 2, Kind: "sample", Payload: runnerPayload},
		{OutboxID: 3, Kind: "sample", Payload: runnerPayload},
	}
	req, _, err := packOutbox(rows, 2, 0)
	if err != nil || len(req.Items) != 2 {
		t.Fatalf("pack items limit: %v (%d items), want 2", err, len(req.Items))
	}
	// Find the body size of one item and set the byte limit just above it.
	_, one, err := packOutbox(rows[:1], 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	req, body, err := packOutbox(rows, 10, len(one)+5)
	if err != nil || len(req.Items) != 1 || len(body) > len(one)+5 {
		t.Fatalf("pack byte limit: %v (items=%d, body=%d, limit=%d), want 1 item", err, len(req.Items), len(body), len(one)+5)
	}
}
