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

// jsonl_line_schema (§12 paso 7, M1.5): IMPLEMENTADA — ver
// jsonl_line_schema.go (streaming por offset R13a, tolerancia por línea R13
// con BOM/CRLF/truncada/D1, dedup H1 con estado acumulado entre pasadas,
// rutas H3 con candidatas C1, subagentes H2 vía toolUseResult.agentId,
// known_discarded H5, filtro de non-transcripts H6d, hash de shape A1) y
// jsonl_line_reader.go (lector streaming). Los tests de contrato viven en
// jsonl_scan_test.go (fixtures documentales en testdata/fixtures/claude-code).

// TODO(post-claude-code): json_dir_scan para opencode legacy storage/ (§3.1,
// estrategia de COMPATIBILIDAD D2: desactivada sin dirs JSON de sesiones).
