# h2-sessionid-ajeno — sessionId de las líneas del subagente ≠ uuid del dir

Hallazgo del test del Encargo 7, aquí EJERCITADO: tras copias/reanudaciones
del transcript, las líneas de un subagente pueden llevar un `sessionId`
DISTINTO al uuid del dir que lo contiene (`<uuid>/subagents/agent-<id>.jsonl`
con `sessionId: <otro-uuid>`).

La identidad NO usa la línea: el id-nativo sale del LAYOUT H2 —
`<uuid-del-dir>/<agentId>` (el uuid del dir padre es el identificador NATIVO
de la sesión padre, el mismo que verifica el enlace spawn
`toolUseResult.agentId`). El `sessionId` de la línea jamás entra en el
agent_id (puede seguir vivo como DATO redactado en attrs, allowlist §6.2).

Cubre:

- **Contrato de identidad asertado:** el subagente resulta
  `claude-code:<uuid-del-dir>/<agentId>` — NO
  `claude-code:<sessionId-de-línea>/<agentId>`.
- **Vínculo padre→subagente conservado:** `parent_agent_id` = agent_id de la
  raíz (que SÍ lleva `sessionId` = uuid del archivo).

Schema documental NO observado en disco: `schema_unverified` hasta captura
real (§9.3, nota honesta).
