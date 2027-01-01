package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/config"
)

func taskRejected(taskID string, code contract.ErrorCode, msg string) contract.TaskResult {
	return contract.TaskResult{
		TaskID: taskID, Status: contract.ResultRejected, ErrorCode: string(code),
		Message: msg, FinishedAtMS: time.Now().UnixMilli(),
	}
}

func taskFailed(taskID string, code contract.ErrorCode, msg string) contract.TaskResult {
	return contract.TaskResult{
		TaskID: taskID, Status: contract.ResultFailed, ErrorCode: string(code),
		Message: msg, FinishedAtMS: time.Now().UnixMilli(),
	}
}

func taskSucceeded(taskID string, data any) contract.TaskResult {
	raw, err := contract.MarshalWire(data)
	if err != nil {
		return taskFailed(taskID, contract.CodeInternalError, "cannot encode task result")
	}
	return contract.TaskResult{
		TaskID: taskID, Status: contract.ResultSucceeded, Data: raw,
		FinishedAtMS: time.Now().UnixMilli(),
	}
}

// executeTask is the Runner's executor for the two phase-3 task types.
func (d *Daemon) executeTask(ctx context.Context, task contract.Task, rec *reconciler) contract.TaskResult {
	switch task.Type {
	case contract.TaskReconcileNow:
		return d.execReconcileNow(ctx, task, rec)
	case contract.TaskConfigPatch:
		return d.execConfigPatch(task)
	default:
		return taskRejected(task.TaskID, contract.CodeTaskUnknownType, "unknown task type")
	}
}

func (d *Daemon) execReconcileNow(ctx context.Context, task contract.Task, rec *reconciler) contract.TaskResult {
	if rec == nil {
		return taskFailed(task.TaskID, contract.CodeDaemonUnavailable, "scheduler unavailable")
	}
	out, ok := rec.request(ctx)
	if !ok {
		return taskFailed(task.TaskID, contract.CodeDaemonUnavailable, "request cancelled")
	}
	if out.Err != nil {
		d.log.Logger().Error("daemon: reconcile_now cycle failed", "task_id", task.TaskID, "err", out.Err.Error())
		return taskFailed(task.TaskID, contract.CodeInternalError, "reconciliation failed")
	}
	return taskSucceeded(task.TaskID, contract.ReconcileNowResult{Coalesced: out.Coalesced})
}

type configPatchSpec struct {
	IfRevision *uint64                    `json:"if_revision,omitempty"`
	Patch      map[string]json.RawMessage `json:"patch"`
}

func parseConfigPatchArgs(raw json.RawMessage) (configPatchSpec, error) {
	var spec configPatchSpec
	if err := contract.DecodeStrict(raw, &spec); err != nil {
		return spec, err
	}
	if len(spec.Patch) == 0 {
		return spec, fmt.Errorf("empty patch")
	}
	return spec, nil
}

func parseDurationValue(raw json.RawMessage) (time.Duration, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return 0, fmt.Errorf("duration must be a string")
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration")
	}
	return d, nil
}

func applyConfigPatchValues(cfg *config.Config, patch map[string]json.RawMessage) error {
	for key, raw := range patch {
		switch key {
		case "thresholds.active_after":
			d, err := parseDurationValue(raw)
			if err != nil {
				return err
			}
			cfg.Thresholds.ActiveAfter = config.Duration(d)
		case "thresholds.stale_after":
			d, err := parseDurationValue(raw)
			if err != nil {
				return err
			}
			cfg.Thresholds.StaleAfter = config.Duration(d)
		case "thresholds.tokens_warn":
			var n int64
			if err := json.Unmarshal(raw, &n); err != nil {
				return fmt.Errorf("invalid integer")
			}
			cfg.Thresholds.TokensWarn = n
		case "thresholds.tokens_critical":
			var n int64
			if err := json.Unmarshal(raw, &n); err != nil {
				return fmt.Errorf("invalid integer")
			}
			cfg.Thresholds.TokensCritical = n
		case "thresholds.cost_warn_usd":
			var f float64
			if err := json.Unmarshal(raw, &f); err != nil {
				return fmt.Errorf("invalid number")
			}
			cfg.Thresholds.CostWarnUSD = f
		case "thresholds.cost_critical_usd":
			var f float64
			if err := json.Unmarshal(raw, &f); err != nil {
				return fmt.Errorf("invalid number")
			}
			cfg.Thresholds.CostCriticalUSD = f
		case "watcher.reconcile_interval":
			d, err := parseDurationValue(raw)
			if err != nil {
				return err
			}
			cfg.Watcher.ReconcileInterval = config.Duration(d)
		case "watcher.debounce":
			d, err := parseDurationValue(raw)
			if err != nil {
				return err
			}
			cfg.Watcher.Debounce = config.Duration(d)
		default:
			return fmt.Errorf("key not whitelisted")
		}
	}
	return nil
}

// execConfigPatch applies observer.config.patch: validate everything before
// writing, apply atomically (single rename commits config + revision +
// last_applied_task_id + content hash), update the in-memory config and
// return the resulting revision. A retry of the same task_id finds the task
// already applied in the file and returns the same revision without writing.
func (d *Daemon) execConfigPatch(task contract.Task) contract.TaskResult {
	spec, err := parseConfigPatchArgs(task.Args)
	if err != nil {
		return taskRejected(task.TaskID, contract.CodeTaskArgsInvalid, "invalid arguments")
	}
	d.patchMu.Lock()
	defer d.patchMu.Unlock()
	if d.configPath == "" {
		return taskFailed(task.TaskID, contract.CodeConfigReadFailed, "no configuration path")
	}
	cur, err := config.Load(d.configPath)
	if err != nil {
		return taskFailed(task.TaskID, contract.CodeConfigReadFailed, "cannot read configuration")
	}
	// Idempotent retry: the previous attempt may have committed the file but
	// crashed before storing the result in the inbox.
	if rev, ok := cur.AppliedTask(task.TaskID); ok {
		return taskSucceeded(task.TaskID, contract.ConfigPatchResult{Revision: rev})
	}
	rev := cur.Revision()
	if spec.IfRevision != nil && *spec.IfRevision != rev {
		return taskRejected(task.TaskID, contract.CodeRevisionConflict, "revision conflict")
	}
	next := cur
	if err := applyConfigPatchValues(&next, spec.Patch); err != nil {
		return taskRejected(task.TaskID, contract.CodeTaskArgsInvalid, "invalid patch")
	}
	// The contract validates rules between keys present in the patch; the node
	// validates the resulting full configuration too.
	if next.Thresholds.ActiveAfter.D() >= next.Thresholds.StaleAfter.D() {
		return taskRejected(task.TaskID, contract.CodeTaskArgsInvalid, "invalid resulting configuration")
	}
	if err := next.Validate(); err != nil {
		return taskRejected(task.TaskID, contract.CodeTaskArgsInvalid, "invalid resulting configuration")
	}
	next, err = next.WithManaged(rev+1, task.TaskID)
	if err != nil {
		return taskFailed(task.TaskID, contract.CodeInternalError, "cannot prepare configuration")
	}
	if err := config.SaveFile(d.configPath, next); err != nil {
		d.log.Logger().Error("daemon: config.patch write failed", "task_id", task.TaskID, "err", err.Error())
		return taskFailed(task.TaskID, contract.CodeConfigWriteFailed, "configuration write failed")
	}
	d.setConfig(next)
	return taskSucceeded(task.TaskID, contract.ConfigPatchResult{Revision: rev + 1})
}
