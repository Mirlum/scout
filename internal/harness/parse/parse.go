package parse

// Estrategias de parser builtin (§3.1). Lo declarativo NO es scripting: son 3
// estrategias Go parametrizables; lo que no quepa va a la capa ejecutable (§3.2).
const (
	StrategyJSONLLineSchema = "jsonl_line_schema" // transcript JSONL (claude-code)
	StrategySQLiteTableScan = "sqlite_table_scan" // opencode.db / state.db (solo lectura, §3.1)
	StrategyJSONDirScan     = "json_dir_scan"     // opencode legacy storage/
)

// TODO(M1.3, §12 paso 3): jsonl_line_schema con params entries/usageEntry y
// tolerant: true (líneas no reconocidas → contador unknown_lines, nunca error
// fatal; alimenta UNKNOWN). Errores de parseo registran offset/hash de
// posición, JAMÁS la línea cruda (D1).
// TODO(M1.5, §12 paso 7): sqlite_table_scan con las reglas de acceso a SQLite
// ajeno (solo lectura `mode=ro`, busy_timeout, sin checkpoints/escrituras,
// lectura de .db + -wal + -shm; immutable=1 solo fixtures, D2).
// TODO(post-opencode): json_dir_scan para opencode legacy storage/ (§3.1).
