package parse

// Estrategias de parser builtin (§3.1). Lo declarativo NO es scripting: son 3
// estrategias Go parametrizables; lo que no quepa va a la capa ejecutable (§3.2).
const (
	StrategyJSONLLineSchema = "jsonl_line_schema" // transcript JSONL (claude-code)
	StrategySQLiteTableScan = "sqlite_table_scan" // opencode.db / state.db (solo lectura, §3.1)
	StrategyJSONDirScan     = "json_dir_scan"     // opencode legacy storage/
)

// sqlite_table_scan (§12 paso 3, M1.3): IMPLEMENTADA — ver
// sqlite_table_scan.go (plan de lectura C1/D7, json_extract C2/R16, deny dura
// C3, solo-v2 C4, proyección explícita o, G1/G2 como tests, estados E1 D5,
// R14, D6/X2). Los tests de contrato viven en sqlite_scan_test.go.

// TODO(M1.5, §12 paso 7): jsonl_line_schema con params entries/usageEntry y
// tolerant: true (líneas no reconocidas → contador unknown_lines, nunca error
// fatal; alimenta UNKNOWN). Errores de parseo registran offset/hash de
// posición, JAMÁS la línea cruda (D1).
//
// TODO(post-opencode): json_dir_scan para opencode legacy storage/ (§3.1,
// estrategia de COMPATIBILIDAD D2: desactivada sin dirs JSON de sesiones).
