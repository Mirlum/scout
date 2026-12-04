# base — transcript completo (§9.1)

Transcript `<session-uuid>.jsonl` con el set documentado de tipos de entrada
(§2.1, H5): `user` (prompt humano y tool_result — doble semántica),
`assistant` (con `message.model`/`message.id`/`message.usage` — H3),
`system` (estructural), y los bookkeeping `known_discarded`
(file-history-snapshot, summary, attachment, ai-title, custom-title,
agent-name, permission-mode — NO inflan `unknown_lines`).

Cubre además:

- **H1 implícito:** el turno `msg_01` ocupa TRES líneas assistant con el
  MISMO usage → dedup por `message.id` (tokens = 275, no la suma naive 605).
- **tool_calls** por CONTEO de bloques `tool_use` (2) — el contenido jamás se
  extrae (§6.2).
- Golden: una fuente raíz, estado OK/historica, confidence measured.

Schema documental NO observado en disco (host sin claude-code):
`schema_unverified` hasta captura real (§9.3, nota honesta).
