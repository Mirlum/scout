package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Task inbox states.
const (
	TaskStateReceived  = "received"
	TaskStateExecuting = "executing"
	TaskStateDone      = "done"
	TaskStateRejected  = "rejected"
)

// TaskRow is one persistent task in the inbox.
type TaskRow struct {
	TaskID       string
	Type         string
	Version      int
	Args         string
	IssuedAtMS   int64
	ExpiresAtMS  int64
	CentralKeyID string
	Signature    string
	State        string
	ReceivedAtMS int64
	StartedAtMS  *int64
	FinishedAtMS *int64
	ResultJSON   string
	UploadedAtMS *int64
}

const taskColumns = `task_id, type, version, args, issued_at_ms, expires_at_ms,
	central_key_id, signature, state, received_at_ms, started_at_ms,
	finished_at_ms, COALESCE(result_json, ''), uploaded_at_ms`

func scanTask(scan func(dest ...any) error) (TaskRow, error) {
	var r TaskRow
	var started, finished, uploaded sql.NullInt64
	if err := scan(&r.TaskID, &r.Type, &r.Version, &r.Args, &r.IssuedAtMS, &r.ExpiresAtMS,
		&r.CentralKeyID, &r.Signature, &r.State, &r.ReceivedAtMS, &started,
		&finished, &r.ResultJSON, &uploaded); err != nil {
		return TaskRow{}, err
	}
	if started.Valid {
		v := started.Int64
		r.StartedAtMS = &v
	}
	if finished.Valid {
		v := finished.Int64
		r.FinishedAtMS = &v
	}
	if uploaded.Valid {
		v := uploaded.Int64
		r.UploadedAtMS = &v
	}
	return r, nil
}

func getTaskQuery(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, taskID string) (*TaskRow, error) {
	r, err := scanTask(q.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM task_inbox WHERE task_id = ?`, taskID).Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// EnsureTask persists a received task unless task_id already exists. If the
// task already exists and is terminal, its stored result is marked for
// re-upload (uploaded_at_ms -> NULL) so a duplicate delivery returns the
// stored result without re-execution. It returns the existing row when the
// task was already present, or nil when it was inserted.
func (s *Store) EnsureTask(ctx context.Context, row TaskRow, nowMS int64) (*TaskRow, error) {
	var existing *TaskRow
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		existing, err = getTaskQuery(ctx, tx, row.TaskID)
		if err != nil {
			return fmt.Errorf("store: reading task %s: %w", row.TaskID, err)
		}
		if existing != nil {
			if (existing.State == TaskStateDone || existing.State == TaskStateRejected) && existing.ResultJSON != "" && existing.UploadedAtMS != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE task_inbox SET uploaded_at_ms = NULL WHERE task_id = ?`, row.TaskID); err != nil {
					return err
				}
				existing.UploadedAtMS = nil
			}
			return nil
		}
		if row.State == "" {
			row.State = TaskStateReceived
		}
		if row.ReceivedAtMS == 0 {
			row.ReceivedAtMS = nowMS
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO task_inbox (task_id, type, version, args, issued_at_ms, expires_at_ms,
				central_key_id, signature, state, received_at_ms, started_at_ms, finished_at_ms,
				result_json, uploaded_at_ms, last_error_code)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
			row.TaskID, row.Type, row.Version, row.Args, row.IssuedAtMS, row.ExpiresAtMS,
			row.CentralKeyID, row.Signature, row.State, row.ReceivedAtMS,
			nullInt64(row.StartedAtMS), nullInt64(row.FinishedAtMS),
			nullString(row.ResultJSON), nullInt64(row.UploadedAtMS)); err != nil {
			return fmt.Errorf("store: inserting task %s: %w", row.TaskID, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return existing, nil
}

// RunnableTasks returns up to limit tasks in received/executing state, oldest
// first. 'executing' rows are included so a crash mid-execution is retried
// (the v0 executors are idempotent).
func (s *Store) RunnableTasks(ctx context.Context, limit int) ([]TaskRow, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskColumns+` FROM task_inbox
		WHERE state IN (?, ?) ORDER BY received_at_ms, rowid LIMIT ?`,
		TaskStateReceived, TaskStateExecuting, limit)
	if err != nil {
		return nil, fmt.Errorf("store: reading runnable tasks: %w", err)
	}
	defer rows.Close()
	var out []TaskRow
	for rows.Next() {
		r, err := scanTask(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkTaskExecuting moves a task to the executing state (idempotent).
func (s *Store) MarkTaskExecuting(ctx context.Context, taskID string, startedAtMS int64) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE task_inbox
			SET state = ?, started_at_ms = COALESCE(started_at_ms, ?)
			WHERE task_id = ? AND state IN (?, ?)`,
			TaskStateExecuting, startedAtMS, taskID, TaskStateReceived, TaskStateExecuting)
		if err != nil {
			return fmt.Errorf("store: marking task %s executing: %w", taskID, err)
		}
		return nil
	})
}

// CompleteTask stores the terminal state and the full result JSON. The result
// stays pending upload (uploaded_at_ms = NULL) until the central acknowledges.
func (s *Store) CompleteTask(ctx context.Context, taskID, state, resultJSON string, finishedAtMS int64) error {
	if state != TaskStateDone && state != TaskStateRejected {
		return fmt.Errorf("store: invalid terminal task state %q", state)
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE task_inbox
			SET state = ?, result_json = ?, finished_at_ms = ?, uploaded_at_ms = NULL
			WHERE task_id = ?`, state, resultJSON, finishedAtMS, taskID); err != nil {
			return fmt.Errorf("store: completing task %s: %w", taskID, err)
		}
		return nil
	})
}

// UnuploadedResults returns up to limit terminal tasks whose stored result
// has not yet been acknowledged by the central, oldest result first.
func (s *Store) UnuploadedResults(ctx context.Context, limit int) ([]TaskRow, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskColumns+` FROM task_inbox
		WHERE result_json IS NOT NULL AND uploaded_at_ms IS NULL
		ORDER BY finished_at_ms, rowid LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: reading unuploaded task results: %w", err)
	}
	defer rows.Close()
	var out []TaskRow
	for rows.Next() {
		r, err := scanTask(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TaskInboxStats summarizes the task inbox for status/doctor.
type TaskInboxStats struct {
	Received      int
	Executing     int
	Done          int
	Rejected      int
	PendingUpload int
}

// TaskInboxStats reads the task inbox counters (read-only friendly).
func (s *Store) TaskInboxStats(ctx context.Context) (TaskInboxStats, error) {
	var out TaskInboxStats
	rows, err := s.db.QueryContext(ctx, `
		SELECT state, count(*),
		       SUM(CASE WHEN result_json IS NOT NULL AND uploaded_at_ms IS NULL THEN 1 ELSE 0 END)
		FROM task_inbox GROUP BY state`)
	if err != nil {
		return out, fmt.Errorf("store: reading task inbox stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		var pending sql.NullInt64
		if err := rows.Scan(&state, &n, &pending); err != nil {
			return out, err
		}
		switch state {
		case TaskStateReceived:
			out.Received = n
		case TaskStateExecuting:
			out.Executing = n
		case TaskStateDone:
			out.Done = n
		case TaskStateRejected:
			out.Rejected = n
		}
		if pending.Valid {
			out.PendingUpload += int(pending.Int64)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	return out, nil
}

// MarkTaskUploaded records the central's acknowledgement of a stored result.
func (s *Store) MarkTaskUploaded(ctx context.Context, taskID string, atMS int64) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE task_inbox SET uploaded_at_ms = ? WHERE task_id = ?`, atMS, taskID); err != nil {
			return fmt.Errorf("store: marking task %s result uploaded: %w", taskID, err)
		}
		return nil
	})
}

func nullInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
