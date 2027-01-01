// Package parse implements the built-in parser strategies declared in the
// manifests (§3.1): jsonl_line_schema (claude-code), sqlite_table_scan
// (opencode.db, hermes state.db), json_dir_scan (opencode legacy storage/),
// jsonl_brain (antigravity's brain/<uuid>/ transcript layout) and
// jsonl_rollout (codex's sessions/YYYY/MM/DD/rollout-*.jsonl store). It parses
// only the cursor delta and tolerates unknown lines/rows.
package parse
