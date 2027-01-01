package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
)

// Outbox discard reasons (wire contract values).
const (
	DiscardReasonRetention = "retention"
	DiscardReasonDiskCap   = "disk_cap"
)

// OutboxRow is one pending outbox item to send.
type OutboxRow struct {
	OutboxID uint64
	SyncSeq  *uint64
	Kind     string
	Payload  string
	ReadyAt  int64
}

// OutboxGap is a contiguous range of outbox ids discarded locally without
// confirmation. It is reported in every heartbeat until acknowledged.
type OutboxGap struct {
	From        uint64
	To          uint64
	Reason      string
	DiscardedAt int64
}

// OutboxSummary is the outbox state reported in the heartbeat.
type OutboxSummary struct {
	PendingCount     int
	OldestPendingID  *uint64
	NewestAssignedID *uint64
	Discarded        []OutboxGap
}

// OutboxResult is the terminal outcome of one push item. Non-terminal
// (retryable) results must not be passed here: the row stays pending.
type OutboxResult struct {
	OutboxID uint64
	Terminal bool
	Status   string // 'accepted' | 'duplicate' | 'rejected_permanent'
}

// OutboxGapAck confirms a discarded range from the central heartbeat response.
type OutboxGapAck struct {
	From   uint64
	To     uint64
	Reason string
}

// OutboxSummary reads the outbox state for the heartbeat.
func (s *Store) OutboxSummary(ctx context.Context) (OutboxSummary, error) {
	var sum OutboxSummary
	var oldest sql.NullInt64
	var newest int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT
		  (SELECT COUNT(*) FROM sync_outbox WHERE acked_at IS NULL),
		  (SELECT MIN(outbox_id) FROM sync_outbox WHERE acked_at IS NULL),
		  COALESCE(
		    (SELECT seq FROM sqlite_sequence WHERE name = 'sync_outbox'),
		    (SELECT COALESCE(MAX(outbox_id), 0) FROM sync_outbox)
		  )`).Scan(&sum.PendingCount, &oldest, &newest); err != nil {
		return sum, fmt.Errorf("store: reading outbox summary: %w", err)
	}
	if oldest.Valid {
		v := uint64(oldest.Int64)
		sum.OldestPendingID = &v
	}
	if newest > 0 {
		v := uint64(newest)
		sum.NewestAssignedID = &v
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT from_outbox_id, to_outbox_id, reason, discarded_at
		FROM outbox_gaps WHERE acked_at IS NULL
		ORDER BY from_outbox_id, to_outbox_id`)
	if err != nil {
		return sum, fmt.Errorf("store: reading outbox gaps: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var from, to, at int64
		var reason string
		if err := rows.Scan(&from, &to, &reason, &at); err != nil {
			return sum, err
		}
		sum.Discarded = append(sum.Discarded, OutboxGap{From: uint64(from), To: uint64(to), Reason: reason, DiscardedAt: at})
	}
	if err := rows.Err(); err != nil {
		return sum, fmt.Errorf("store: reading outbox gaps: %w", err)
	}
	return sum, nil
}

// OutboxBatch returns up to limit pending rows in outbox_id order.
func (s *Store) OutboxBatch(ctx context.Context, limit int) ([]OutboxRow, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT outbox_id, sync_seq, kind, payload, ready_at
		FROM sync_outbox WHERE acked_at IS NULL
		ORDER BY outbox_id LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: reading pending outbox: %w", err)
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		var id, ready int64
		var seq sql.NullInt64
		var kind, payload string
		if err := rows.Scan(&id, &seq, &kind, &payload, &ready); err != nil {
			return nil, err
		}
		r := OutboxRow{OutboxID: uint64(id), Kind: kind, Payload: payload, ReadyAt: ready}
		if seq.Valid {
			v := uint64(seq.Int64)
			r.SyncSeq = &v
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: reading pending outbox: %w", err)
	}
	return out, nil
}

// ApplyOutboxResults durably marks terminal items (accepted, duplicate,
// permanently rejected). The row keeps its payload until pruned; acked_at is
// what makes it terminal. Retryable results must be omitted.
func (s *Store) ApplyOutboxResults(ctx context.Context, nowMS int64, results []OutboxResult) error {
	if len(results) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, r := range results {
			if !r.Terminal {
				continue
			}
			status := r.Status
			if status == "" {
				status = "accepted"
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE sync_outbox SET acked_at = COALESCE(acked_at, ?), ack_status = COALESCE(ack_status, ?)
				WHERE outbox_id = ?`, nowMS, status, int64(r.OutboxID)); err != nil {
				return fmt.Errorf("store: marking outbox %d as %s: %w", r.OutboxID, status, err)
			}
		}
		return nil
	})
}

// DiscardStaleOutbox deletes unconfirmed items older than maxAgeMS (measured
// from ready_at) and records the discarded ranges as visible gaps (reason
// retention). It implements the contract rule that a node never resends an
// item whose age exceeds the central's dedupe window.
func (s *Store) DiscardStaleOutbox(ctx context.Context, nowMS, maxAgeMS int64) (int, error) {
	if maxAgeMS <= 0 {
		return 0, nil
	}
	cutoff := nowMS - maxAgeMS
	discarded := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		ids, err := selectOutboxIDsTx(ctx, tx, `WHERE acked_at IS NULL AND ready_at < ? ORDER BY outbox_id`, cutoff)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if err := recordDiscardedIDsGapTx(ctx, tx, ids, DiscardReasonRetention, nowMS); err != nil {
			return err
		}
		n, err := deleteOutboxIDsTx(ctx, tx, ids)
		if err != nil {
			return err
		}
		discarded = n
		return nil
	})
	if err != nil {
		return 0, err
	}
	return discarded, nil
}

// AckDiscardedRanges applies central confirmations. A range can partially or
// fully cover local unacked gaps (they may have been merged while the heartbeat
// was in flight); covered portions are removed and uncovered remainders stay
// unacked and will be reported again.
func (s *Store) AckDiscardedRanges(ctx context.Context, nowMS int64, acks []OutboxGapAck) error {
	if len(acks) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, a := range acks {
			if a.From == 0 || a.To < a.From || (a.Reason != DiscardReasonRetention && a.Reason != DiscardReasonDiskCap) {
				continue
			}
			type gap struct {
				id           int64
				from, to, at int64
			}
			rows, err := tx.QueryContext(ctx, `
				SELECT id, from_outbox_id, to_outbox_id, discarded_at FROM outbox_gaps
				WHERE acked_at IS NULL AND reason = ? AND from_outbox_id <= ? AND to_outbox_id >= ?`,
				a.Reason, int64(a.To), int64(a.From))
			if err != nil {
				return fmt.Errorf("store: reading gaps to ack: %w", err)
			}
			var gaps []gap
			for rows.Next() {
				var g gap
				if err := rows.Scan(&g.id, &g.from, &g.to, &g.at); err != nil {
					rows.Close()
					return err
				}
				gaps = append(gaps, g)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, g := range gaps {
				if _, err := tx.ExecContext(ctx, `DELETE FROM outbox_gaps WHERE id = ?`, g.id); err != nil {
					return err
				}
				if g.from < int64(a.From) {
					if err := insertRawGapTx(ctx, tx, g.from, int64(a.From)-1, a.Reason, g.at); err != nil {
						return err
					}
				}
				if g.to > int64(a.To) {
					if err := insertRawGapTx(ctx, tx, int64(a.To)+1, g.to, a.Reason, g.at); err != nil {
						return err
					}
				}
			}
			_ = nowMS
		}
		return nil
	})
}

// LastSampleAt returns the ts of the newest persisted sample, or nil when
// there is none. It is only a heartbeat hint; the central evaluates freshness
// on its own reception clock.
func (s *Store) LastSampleAt(ctx context.Context) (*int64, error) {
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(ts) FROM samples`).Scan(&v); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("store: reading last sample ts: %w", err)
	}
	if !v.Valid {
		return nil, nil
	}
	out := v.Int64
	return &out, nil
}

// --- internal helpers shared with Compact ---------------------------------

func selectOutboxIDsTx(ctx context.Context, tx *sql.Tx, whereOrder string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT outbox_id FROM sync_outbox `+whereOrder, args...)
	if err != nil {
		return nil, fmt.Errorf("store: selecting outbox ids: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func deleteOutboxIDsTx(ctx context.Context, tx *sql.Tx, ids []int64) (int, error) {
	deleted := 0
	for _, id := range ids {
		res, err := tx.ExecContext(ctx, `DELETE FROM sync_outbox WHERE outbox_id = ?`, id)
		if err != nil {
			return deleted, fmt.Errorf("store: deleting outbox row %d: %w", id, err)
		}
		deleted += int(affectedRows(res))
	}
	return deleted, nil
}

// recordDiscardedIDsGapTx records sorted/unsorted outbox ids as discarded
// ranges, grouping consecutive ids so the gap is visible in the heartbeat.
func recordDiscardedIDsGapTx(ctx context.Context, tx *sql.Tx, ids []int64, reason string, nowMS int64) error {
	if len(ids) == 0 {
		return nil
	}
	sorted := append([]int64(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	from, to := sorted[0], sorted[0]
	flush := func() error {
		if from <= 0 || to < from {
			return nil
		}
		return recordDiscardedRangeTx(ctx, tx, from, to, reason, nowMS)
	}
	for _, id := range sorted[1:] {
		if id == to+1 {
			to = id
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		from, to = id, id
	}
	return flush()
}

// recordDiscardedRangeTx inserts [from,to], merging it with adjacent or
// overlapping unacked gaps of the same reason so the table stays compact.
func recordDiscardedRangeTx(ctx context.Context, tx *sql.Tx, from, to int64, reason string, nowMS int64) error {
	if from <= 0 || to < from {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, from_outbox_id, to_outbox_id FROM outbox_gaps
		WHERE acked_at IS NULL AND reason = ? AND from_outbox_id <= ? AND to_outbox_id >= ?
		ORDER BY from_outbox_id`, reason, to+1, from-1)
	if err != nil {
		return fmt.Errorf("store: reading adjacent gaps: %w", err)
	}
	type gap struct{ id, from, to int64 }
	var overlaps []gap
	for rows.Next() {
		var g gap
		if err := rows.Scan(&g.id, &g.from, &g.to); err != nil {
			rows.Close()
			return err
		}
		overlaps = append(overlaps, g)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, g := range overlaps {
		if g.from < from {
			from = g.from
		}
		if g.to > to {
			to = g.to
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM outbox_gaps WHERE id = ?`, g.id); err != nil {
			return err
		}
	}
	return insertRawGapTx(ctx, tx, from, to, reason, nowMS)
}

func insertRawGapTx(ctx context.Context, tx *sql.Tx, from, to int64, reason string, atMS int64) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO outbox_gaps (from_outbox_id, to_outbox_id, reason, discarded_at, acked_at)
		VALUES (?, ?, ?, ?, NULL)`, from, to, reason, atMS); err != nil {
		return fmt.Errorf("store: recording discarded range [%d,%d]: %w", from, to, err)
	}
	return nil
}
