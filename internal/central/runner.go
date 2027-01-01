package central

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/store"
)

// ErrRetryLater is returned by SyncOutboxOnce when the central accepted the
// request but asked some items to be retried later (rejected with
// retryable=true). Those items stay pending; nothing was lost.
var ErrRetryLater = errors.New("central: items asked to retry later")

// ErrNotEnrolled is returned when the local enrollment state/key disappeared
// (for example after `scout central leave` while the daemon is running). All
// sync loops stop without sending anything else.
var ErrNotEnrolled = errors.New("central: node is not enrolled locally")

// RunnerOptions configures the node-side sync runner.
type RunnerOptions struct {
	Store             *store.Store
	Client            *Client
	State             State
	StateDir          string // if set and central keys rotate, state is re-saved
	InstanceID        string
	BinaryVersion     string
	SchemaVersion     string
	DaemonStartedAtMS int64
	Logger            *slog.Logger
	Now               func() time.Time

	// Phase 3: capabilities announced in the heartbeat (local allowlist),
	// applied config revision, and the executor of accepted tasks.
	Capabilities   func() []contract.TaskCapability
	ConfigRevision func() uint64
	ExecuteTask    func(ctx context.Context, task contract.Task) contract.TaskResult
	// StillEnrolled is checked before every request/batch; returning false
	// stops the sync loops cleanly (used by `scout central leave`).
	StillEnrolled func() bool

	// Test/diagnostic overrides; zero means the production default.
	HeartbeatInterval  time.Duration
	OutboxInterval     time.Duration
	HeartbeatRetryMax  time.Duration
	OutboxRetryMax     time.Duration
	TaskPollWaitMS     int64
	TaskPollInterval   time.Duration
	TaskWorkerInterval time.Duration
}

// Runner runs the two independent outbound loops of the resident daemon:
// heartbeat (fixed cadence, never carries tasks) and outbox push. A failure in
// one loop never changes the cadence or state of the other.
type Runner struct {
	store             *store.Store
	client            *Client
	stateDir          string
	instanceID        string
	binaryVersion     string
	schemaVersion     string
	daemonStartedAtMS int64
	log               *slog.Logger
	now               func() time.Time

	heartbeatInterval  time.Duration
	outboxInterval     time.Duration
	heartbeatRetryMax  time.Duration
	outboxRetryMax     time.Duration
	taskPollWaitMS     int64
	taskPollInterval   time.Duration
	taskWorkerInterval time.Duration
	capabilitiesFn     func() []contract.TaskCapability
	configRevisionFn   func() uint64
	executeTask        func(ctx context.Context, task contract.Task) contract.TaskResult
	stillEnrolled      func() bool
	taskWake           chan struct{}

	mu           sync.Mutex // guards state, sendMaxItems, sendMaxBytes
	state        State
	sendMaxItems int
	sendMaxBytes int
}

// NewRunner validates options and builds a Runner.
func NewRunner(opts RunnerOptions) (*Runner, error) {
	if opts.Store == nil || opts.Client == nil {
		return nil, errors.New("central: runner requires a store and a client")
	}
	if err := opts.State.Validate(); err != nil {
		return nil, fmt.Errorf("central: runner state: %w", err)
	}
	if !contract.ValidInstanceID(opts.InstanceID) {
		return nil, errors.New("central: runner requires a valid instance_id")
	}
	if opts.BinaryVersion == "" {
		opts.BinaryVersion = "dev"
	}
	if !contract.ValidVersion(opts.BinaryVersion) {
		return nil, fmt.Errorf("central: invalid binary version %q", opts.BinaryVersion)
	}
	if !contract.ValidVersion(opts.SchemaVersion) {
		return nil, fmt.Errorf("central: invalid schema version %q", opts.SchemaVersion)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.DaemonStartedAtMS <= 0 {
		opts.DaemonStartedAtMS = opts.Now().UnixMilli()
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	hbi := opts.HeartbeatInterval
	if hbi <= 0 {
		hbi = time.Duration(opts.State.HeartbeatIntervalMS) * time.Millisecond
	}
	if hbi <= 0 {
		hbi = time.Duration(contract.HeartbeatIntervalMS) * time.Millisecond
	}
	obi := opts.OutboxInterval
	if obi <= 0 {
		obi = 5 * time.Second
	}
	hmax := opts.HeartbeatRetryMax
	if hmax <= 0 {
		hmax = 5 * time.Minute
	}
	omax := opts.OutboxRetryMax
	if omax <= 0 {
		omax = time.Minute
	}
	s := opts.State
	s.CentralKeys = append([]contract.CentralKey(nil), s.CentralKeys...)
	maxItems := opts.State.Limits.MaxBatchItems
	if maxItems <= 0 || maxItems > contract.MaxBatchItems {
		maxItems = contract.MaxBatchItems
	}
	maxBytes := opts.State.Limits.MaxBodyBytes
	if maxBytes <= 0 || maxBytes > contract.MaxBodyBytes {
		maxBytes = contract.MaxBodyBytes
	}
	pollWait := opts.TaskPollWaitMS
	if pollWait <= 0 {
		pollWait = 25_000
	}
	if pollWait > contract.MaxTaskPollWaitMS {
		pollWait = contract.MaxTaskPollWaitMS
	}
	pollInterval := opts.TaskPollInterval
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}
	workerInterval := opts.TaskWorkerInterval
	if workerInterval <= 0 {
		workerInterval = 500 * time.Millisecond
	}
	return &Runner{
		store: opts.Store, client: opts.Client, stateDir: opts.StateDir,
		instanceID: opts.InstanceID, binaryVersion: opts.BinaryVersion,
		schemaVersion: opts.SchemaVersion, daemonStartedAtMS: opts.DaemonStartedAtMS,
		log: opts.Logger, now: opts.Now,
		heartbeatInterval: hbi, outboxInterval: obi,
		heartbeatRetryMax: hmax, outboxRetryMax: omax,
		taskPollWaitMS: pollWait, taskPollInterval: pollInterval,
		taskWorkerInterval: workerInterval,
		capabilitiesFn:     opts.Capabilities, configRevisionFn: opts.ConfigRevision,
		executeTask: opts.ExecuteTask, stillEnrolled: opts.StillEnrolled,
		taskWake: make(chan struct{}, 1),
		state:    s, sendMaxItems: maxItems, sendMaxBytes: maxBytes,
	}, nil
}

func (r *Runner) nowMS() int64 { return r.now().UnixMilli() }

func (r *Runner) enrolled() bool { return r.stillEnrolled == nil || r.stillEnrolled() }

func (r *Runner) stateSnapshot() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.state
	s.CentralKeys = append([]contract.CentralKey(nil), r.state.CentralKeys...)
	return s
}

// HeartbeatOnce sends one signed heartbeat and applies the central's
// confirmations of discarded ranges. It never sends or fetches tasks.
func (r *Runner) HeartbeatOnce(ctx context.Context) error {
	if !r.enrolled() {
		return ErrNotEnrolled
	}
	summary, err := r.store.OutboxSummary(ctx)
	if err != nil {
		return err
	}
	lastSample, err := r.store.LastSampleAt(ctx)
	if err != nil {
		return err
	}
	outbox := contract.OutboxState{
		OldestPendingID:  summary.OldestPendingID,
		NewestAssignedID: summary.NewestAssignedID,
		PendingCount:     summary.PendingCount,
	}
	for _, g := range summary.Discarded {
		outbox.Discarded = append(outbox.Discarded, contract.DiscardedRange{
			From: g.From, To: g.To, Reason: g.Reason, DiscardedAtMS: g.DiscardedAt,
		})
	}
	caps := []contract.TaskCapability{}
	if r.capabilitiesFn != nil {
		if c := r.capabilitiesFn(); c != nil {
			caps = c
		}
	}
	var rev uint64
	if r.configRevisionFn != nil {
		rev = r.configRevisionFn()
	}
	hb := contract.HeartbeatRequest{
		BinaryVersion:     r.binaryVersion,
		SchemaVersion:     r.schemaVersion,
		WireVersion:       contract.WireVersion,
		DaemonStartedAtMS: r.daemonStartedAtMS,
		LastSampleAtMS:    lastSample,
		Outbox:            outbox,
		Capabilities:      caps,
		ConfigRevision:    rev,
	}
	if err := hb.Validate(); err != nil {
		return fmt.Errorf("central: invalid heartbeat: %w", err)
	}
	st := r.stateSnapshot()
	before := append([]contract.CentralKey(nil), st.CentralKeys...)

	r.mu.Lock()
	resp, err := r.client.Heartbeat(ctx, &r.state, hb, r.instanceID)
	after := append([]contract.CentralKey(nil), r.state.CentralKeys...)
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if r.stateDir != "" && !centralKeysEqual(before, after) {
		if err := SaveState(r.stateDir, r.stateSnapshot()); err != nil {
			r.log.Warn("central: could not persist rotated central keys", "err", err.Error())
		}
	}
	var acks []store.OutboxGapAck
	for _, a := range resp.AckedDiscarded {
		acks = append(acks, store.OutboxGapAck{From: a.From, To: a.To, Reason: a.Reason})
	}
	if len(acks) == 0 {
		return nil
	}
	return r.store.AckDiscardedRanges(ctx, r.nowMS(), acks)
}

func centralKeysEqual(a, b []contract.CentralKey) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SyncOutboxOnce pushes pending items in batches respecting the announced
// limits and applies the per-item results durably. A 413 shrinks the batch
// for the next attempt; a permanently rejected item is terminal and does not
// block the rest; retryable rejections stay pending and return ErrRetryLater.
func (r *Runner) SyncOutboxOnce(ctx context.Context) error {
	if !r.enrolled() {
		return ErrNotEnrolled
	}
	st := r.stateSnapshot()
	if discarded, err := r.store.DiscardStaleOutbox(ctx, r.nowMS(), st.DedupeWindowMS); err != nil {
		return err
	} else if discarded > 0 {
		r.log.Info("central: discarded stale unconfirmed outbox items", "count", discarded)
	}
	const maxBatchesPerCall = 20
	for batchNo := 0; batchNo < maxBatchesPerCall; batchNo++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !r.enrolled() {
			return ErrNotEnrolled
		}
		maxItems, maxBytes := r.batchLimits()
		rows, err := r.store.OutboxBatch(ctx, maxItems)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		req, body, err := packOutbox(rows, maxItems, maxBytes)
		if err != nil {
			return err
		}
		if len(req.Items) == 0 {
			return nil
		}
		resp, err := r.client.PushOutbox(ctx, st, r.instanceID, req)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == 413 {
				if tightened := r.tightenBatch(apiErr.Code, len(req.Items), len(body), maxItems, maxBytes); tightened {
					r.log.Info("central: outbox batch rejected as too large; shrinking batch", "items", len(req.Items), "bytes", len(body))
					continue
				}
			}
			return err
		}
		now := r.nowMS()
		var terminal []store.OutboxResult
		retryable := 0
		for _, res := range resp.Results {
			switch res.Status {
			case contract.ItemStatusAccepted, contract.ItemStatusDuplicate:
				terminal = append(terminal, store.OutboxResult{OutboxID: res.OutboxID, Terminal: true, Status: res.Status})
			case contract.ItemStatusRejected:
				if res.Retryable {
					retryable++
					continue
				}
				terminal = append(terminal, store.OutboxResult{OutboxID: res.OutboxID, Terminal: true, Status: "rejected_permanent"})
				r.log.Warn("central: outbox item rejected permanently", "outbox_id", res.OutboxID, "code", string(res.Code))
			}
		}
		if err := r.store.ApplyOutboxResults(ctx, now, terminal); err != nil {
			return err
		}
		if retryable > 0 {
			return fmt.Errorf("%w (%d item(s))", ErrRetryLater, retryable)
		}
		if len(req.Items) < maxItems {
			// Fewer rows than the page size: the pending queue is drained.
			return nil
		}
	}
	return nil
}

func (r *Runner) batchLimits() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sendMaxItems, r.sendMaxBytes
}

func (r *Runner) tightenBatch(code contract.ErrorCode, sentItems, sentBytes, curItems, curBytes int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	switch code {
	case contract.CodeBatchTooLarge:
		next := sentItems / 2
		if next < 1 {
			next = 1
		}
		if next < curItems && next < r.sendMaxItems {
			r.sendMaxItems = next
			changed = true
		}
	case contract.CodePayloadTooLarge:
		next := sentBytes / 2
		if next < 1 {
			next = 1
		}
		if next < curBytes && next < r.sendMaxBytes {
			r.sendMaxBytes = next
			changed = true
		}
	}
	return changed
}

// packOutbox packs rows in order while the marshalled request stays within
// maxItems and maxBytes.
func packOutbox(rows []store.OutboxRow, maxItems, maxBytes int) (contract.OutboxPushRequest, []byte, error) {
	var items []contract.OutboxItem
	var body []byte
	for _, row := range rows {
		if len(items) >= maxItems {
			break
		}
		it := contract.OutboxItem{
			OutboxID: row.OutboxID, Kind: row.Kind, SyncSeq: row.SyncSeq,
			Payload: json.RawMessage(row.Payload),
		}
		cand := append(append([]contract.OutboxItem(nil), items...), it)
		b, err := contract.MarshalWire(contract.OutboxPushRequest{Items: cand})
		if err != nil {
			return contract.OutboxPushRequest{}, nil, fmt.Errorf("central: encoding outbox item %d: %w", row.OutboxID, err)
		}
		if maxBytes > 0 && len(b) > maxBytes && len(items) > 0 {
			break
		}
		if maxBytes > 0 && len(b) > maxBytes {
			return contract.OutboxPushRequest{}, nil, fmt.Errorf("central: single outbox item %d exceeds the announced body limit (%d > %d bytes)", row.OutboxID, len(b), maxBytes)
		}
		items = cand
		body = b
	}
	return contract.OutboxPushRequest{Items: items}, body, nil
}

// Run starts the four independent loops (heartbeat, outbox push, task
// long-poll and task worker) and blocks until ctx is done.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		r.loop(ctx, r.heartbeatInterval, r.heartbeatRetryMax, r.HeartbeatOnce, "heartbeat")
	}()
	go func() {
		defer wg.Done()
		r.loop(ctx, r.outboxInterval, r.outboxRetryMax, r.SyncOutboxOnce, "outbox")
	}()
	go func() {
		defer wg.Done()
		r.loop(ctx, r.taskPollInterval, r.outboxRetryMax, r.PollTasksOnce, "task-poll")
	}()
	go func() {
		defer wg.Done()
		r.taskWorkerLoop(ctx)
	}()
	wg.Wait()
}

func (r *Runner) loop(ctx context.Context, interval, maxBackoff time.Duration, fn func(context.Context) error, name string) {
	failures := 0
	for {
		if ctx.Err() != nil {
			return
		}
		err := fn(ctx)
		wait := interval
		if errors.Is(err, ErrNotEnrolled) {
			r.log.Info("central: sync loop stopped: node is no longer enrolled", "loop", name)
			return
		}
		if err != nil && ctx.Err() == nil {
			if fatalSyncError(err) {
				r.log.Warn("central: sync loop stopped by a fatal contract error", "loop", name, "err", err.Error())
				return
			}
			if errors.Is(err, ErrRetryLater) {
				r.log.Debug("central: "+name+" asked to retry later", "err", err.Error())
				wait = interval
			} else {
				failures++
				wait = backoffWait(interval, failures, maxBackoff)
				r.log.Debug("central: "+name+" failed; backing off", "err", err.Error(), "wait", wait.String())
			}
		} else {
			failures = 0
		}
		wait = jitterWait(wait)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// fatalSyncError reports whether retrying cannot help without operator
// action: the node/key was revoked, the instance was superseded by a newer
// buffer, or the central no longer knows the key.
func fatalSyncError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Code {
	case contract.CodeInstanceSuperseded, contract.CodeNodeRevoked,
		contract.CodeKeyRevoked, contract.CodeKeyUnknown:
		return true
	}
	return false
}

func backoffWait(base time.Duration, failures int, max time.Duration) time.Duration {
	d := base
	for i := 1; i < failures && d < max; i++ {
		d *= 2
	}
	if d > max {
		return max
	}
	if d <= 0 {
		return time.Second
	}
	return d
}

// jitterWait adds 0..10% jitter to d so many nodes do not align.
func jitterWait(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	maxJitter := int64(d / 10)
	if maxJitter <= 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(maxJitter+1))
}
