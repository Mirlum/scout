package parse

// Built-in parser strategies (§3.1). The declarative layer is NOT scripting: these are 3
// parameterizable Go strategies; anything that does not fit goes to the executable layer (§3.2).
const (
	StrategyJSONLLineSchema = "jsonl_line_schema" // JSONL transcript (claude-code)
	StrategySQLiteTableScan = "sqlite_table_scan" // opencode.db / state.db (read-only, §3.1)
	StrategyJSONDirScan     = "json_dir_scan"     // opencode legacy storage/
	StrategyJSONLBrain      = "jsonl_brain"       // antigravity brain/<uuid>/ transcript layout (§3.3)
	StrategyJSONLRollout    = "jsonl_rollout"     // codex sessions/YYYY/MM/DD/rollout-*.jsonl (envelope {timestamp,type,payload}; §3.3)
)

// sqlite_table_scan (§12 step 3, M1.3): IMPLEMENTED — see
// sqlite_table_scan.go (reading plan C1/D7, json_extract C2/R16, hard deny
// C3, v2-only C4, explicit projection o, G1/G2 as tests, states E1 D5,
// R14, D6/X2). The contract tests live in sqlite_scan_test.go.

// jsonl_line_schema (§12 step 7, M1.5): IMPLEMENTED — see
// jsonl_line_schema.go (offset streaming R13a, per-line tolerance R13
// with BOM/CRLF/truncated/D1, dedup H1 with state accumulated across passes,
// H3 field paths with candidates C1, subagents H2 via toolUseResult.agentId,
// known_discarded H5, non-transcript filter H6d, shape hash A1) and
// jsonl_line_reader.go (streaming reader). The contract tests live in
// jsonl_scan_test.go (documentary fixtures in testdata/fixtures/claude-code).

// TODO(post-claude-code): json_dir_scan for opencode legacy storage/ (§3.1,
// COMPATIBILITY D2 strategy: disabled without session JSON directories).
