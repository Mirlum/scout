// Package parse implementa las 3 estrategias de parser builtin declaradas en
// los manifiestos (§3.1): jsonl_line_schema (claude-code), sqlite_table_scan
// (opencode.db, hermes state.db) y json_dir_scan (opencode legacy storage/).
// Parse solo el delta del cursor; tolerante a líneas/rows desconocidas.
package parse
