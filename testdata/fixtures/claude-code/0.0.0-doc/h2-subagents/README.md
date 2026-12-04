# h2-subagents — subagentes del mismo harness (H2)

Layout documentado (v1.3, H2): las builds 2.1.x NO intercalan sidechains en
el archivo principal — todas las líneas del principal llevan
`isSidechain: false` y cada subagente vive en
`<session-uuid>/subagents/agent-<agentId>.jsonl` (líneas con
`isSidechain: true`; `agentId` = nombre de archivo; `sessionId` = el de la
raíz).

Cubre:

- **Vínculo padre→subagente VERIFICADO:** `toolUseResult.agentId` del
  tool_result de la llamada `Agent` en la RAÍZ (NO
  `sourceToolAssistantUUID`, que enlaza tool results hacia atrás DENTRO del
  mismo archivo). Los dos subagentes quedan con
  `parent_agent_id` = agent_id de la raíz A.
- **Ausencia = DATO (H6e):** la raíz B no tiene dir `subagents/` — no es
  error, no genera fuentes fantasma; el trabajo de subagentes simplemente no
  existe (leer solo el principal subestima el trabajo SILENCIOSAMENTE: por
  eso el manifiesto declara `subagents/` como fuente adicional).
- Cada subagente produce su PROPIA muestra/agent (fuente adicional del mismo
  harness; el watcher por directorios ya lo cubre).

Schema documental NO observado en disco: `schema_unverified` hasta captura
real (§9.3, nota honesta).
