# Fixtures claude-code — DOCUMENTALES (§12 paso 7, v1.5)

Implementados con la estrategia `jsonl_line_schema` (§3.1, H1–H6 v1.3). El
host de desarrollo **NO tiene claude-code instalado** (ORD v1.3): los shapes
provienen del **análisis documental** del diseño (§2.1) y de fuentes
verificadas públicas del formato del transcript JSONL (`~/.claude/projects/
<slug>/<session-uuid>.jsonl`; subagentes en `<session-uuid>/subagents/
agent-<agentId>.jsonl`); el contenido es 100 % sintético y los secretos son
FALSOS, sembrados a propósito para el canario D1 (§9.2).

**NOTA HONESTA (§9.3):** schema documental NO observado en disco — los
fixtures quedan marcados **`schema_unverified` hasta captura real**: el
parser decide por HASH del shape observado contra fixtures conocidos
(schema_observations, A1); con fixtures documentales, `doctor` reportará
`schema_unverified` hasta que se capture una instalación real. El golden
registra el hash del fixture solo para validar el MECANISMO.

Casos en `0.0.0-doc/` (§9.1/§9.2):

| Caso | Cubre |
|---|---|
| `base/` | Transcript completo: assistant/user/system + bookkeeping `known_discarded` (H5), turno de N líneas con el MISMO usage (H1), tool_result (doble semántica `type: user`, H5), `tool_calls` por conteo. |
| `h1-dedup/` | El MISMO `message.id` en 3 líneas con usage que evoluciona → ÚLTIMO valor gana (H1 CRÍTICO: la suma naive multiplica por el nº de bloques). |
| `h2-subagents/` | Sesión con `subagents/` (2 archivos, `isSidechain: true`, vínculo `toolUseResult.agentId`) + otra sesión SIN `subagents/` (ausencia = dato, H6e). |
| `r13-robustez/` | BOM + CRLF, línea gigante (~600 KB), línea malformada CON secreto (canario D1), tipo desconocido (`unknown_lines`), non-transcripts tolerados en el dir del slug (H6d) y ÚLTIMA línea truncada (append concurrente, R13d). |
| `resume/` | El MISMO session-uuid con timestamps a días de distancia (H5: el resume REABRE el archivo; sin registro terminal). |

- **Golden:** `manifest-expected.json` por caso (estado + confidence + flags);
  regenerable con `AGENTWATCH_GOLDEN_UPDATE=1`.
- **Generador:** `gen/gen.go` — `go run
  testdata/fixtures/claude-code/0.0.0-doc/gen/gen.go` (sintético,
  determinista, sin acceso al host; los READMEs NO los toca).
- El manifiesto `claude-code.yaml` (DOCUMENTAL v1.5, §3.3) valida la
  extracción contra estos fixtures; el hash del shape observado alimenta
  `schema_observations`/`schema_unverified` (A1/§9.5).
