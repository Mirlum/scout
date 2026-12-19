// Package store implements the local SQLite buffer <datadir>/buffer.db in WAL
// mode (§5): a consolidated schema of 6 contract tables + 1 auxiliary table,
// one writer, retention and compaction (hourly rollup before raw-data
// pruning, C5), a future sync outbox, and schema observations for drift
// (A1).
package store
