package daemon

import (
	"context"
	"errors"
	"time"
)

var errDaemonStopping = errors.New("daemon: stopping")

// reconcileOutcome is the result of one reconciliation cycle as seen by the
// observer.reconcile_now tasks it satisfied.
type reconcileOutcome struct {
	StartedAtMS  int64
	FinishedAtMS int64
	Coalesced    bool
	Err          error
}

type reconcileRequest struct {
	done chan reconcileOutcome
}

// reconciler is the single worker that serves observer.reconcile_now with
// coalescing: requests pending or concurrent with a running reconciliation
// share that cycle's outcome (the first one non-coalesced, the rest
// coalesced=true); a request arriving after the cycle finished starts a new
// cycle.
type reconciler struct {
	d        *Daemon
	requests chan reconcileRequest
	// cycle overrides the reconciliation function in tests; nil means
	// d.runCycle serialized under stopMu.
	cycle func(context.Context) error
}

func newReconciler(d *Daemon) *reconciler {
	return &reconciler{d: d, requests: make(chan reconcileRequest)}
}

func (r *reconciler) runCycle(ctx context.Context) error {
	r.d.stopMu.Lock()
	defer r.d.stopMu.Unlock()
	if r.d.store == nil || r.d.log == nil {
		return errDaemonStopping
	}
	return r.d.runCycle(ctx, time.Now())
}

// request enqueues one reconcile_now task and waits for its outcome. ok is
// false if the caller's context was cancelled first.
func (r *reconciler) request(ctx context.Context) (reconcileOutcome, bool) {
	ch := make(chan reconcileOutcome, 1)
	select {
	case r.requests <- reconcileRequest{done: ch}:
	case <-ctx.Done():
		return reconcileOutcome{}, false
	}
	select {
	case out := <-ch:
		return out, true
	case <-ctx.Done():
		return reconcileOutcome{}, false
	}
}

func (r *reconciler) run(ctx context.Context) {
	for {
		var first reconcileRequest
		select {
		case <-ctx.Done():
			return
		case first = <-r.requests:
		}
		waiters := []reconcileRequest{first}
		done := make(chan error, 1)
		started := time.Now().UnixMilli()
		cycle := r.cycle
		if cycle == nil {
			cycle = r.runCycle
		}
		go func() {
			done <- cycle(ctx)
		}()
		for collect := true; collect; {
			select {
			case req := <-r.requests:
				waiters = append(waiters, req)
			case err := <-done:
				finished := time.Now().UnixMilli()
				for i, w := range waiters {
					w.done <- reconcileOutcome{StartedAtMS: started, FinishedAtMS: finished, Coalesced: i > 0, Err: err}
				}
				collect = false
			case <-ctx.Done():
				// Never leave the cycle goroutine touching the store after
				// shutdown: wait for it, answer waiters (channels are
				// buffered) and exit.
				err := <-done
				finished := time.Now().UnixMilli()
				for i, w := range waiters {
					w.done <- reconcileOutcome{StartedAtMS: started, FinishedAtMS: finished, Coalesced: i > 0, Err: err}
				}
				return
			}
		}
	}
}
