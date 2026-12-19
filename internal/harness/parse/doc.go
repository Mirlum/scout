// Package parse implements the 3 built-in parser strategies declared in
// the manifests (§3.1): jsonl_line_schema (claude-code), sqlite_table_scan
// (opencode.db, hermes state.db), and json_dir_scan (opencode legacy storage/).
// It parses only the cursor delta and tolerates unknown lines/rows.
package parse
