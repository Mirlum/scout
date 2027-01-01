// Fixtures antigravity (§9.1): REAL-SHAPE, synthetic content.

// La forma (los keys por `type`, y qué `type` existe en cada raíz) se VERIFICÓ
// contra la instalación real del host (Google Antigravity, `~/.gemini/antigravity`
// y `~/.gemini/antigravity-ide`, sesiones reales, 2026-12-30) leyendo SOLO la
// estructura (nombres de keys y sus tipos de valor: todos escalares o arrays;
// `thinking`/`error` son String, `tool_calls`/`truncated_fields` son arrays — no
// hay mapas anidados). El `content` es SINTÉTICO (placeholders) y nunca entra en
// la extracción (§6.2): el fixture es metrics-only.

// Dos raíces, dos formas DISTINTAS (ambas certificadas):
//   - `1.0.0-doc/`     → raíz desktop `~/.gemini/antigravity`:
//       12 `type` (CHECKPOINT, CODE_ACTION, CONVERSATION_HISTORY,
//       ERROR_MESSAGE, GENERIC, GREP_SEARCH, LIST_DIRECTORY,
//       PLANNER_RESPONSE, RUN_COMMAND, SYSTEM_MESSAGE, USER_INPUT, VIEW_FILE)
//       hash 9b8f729e5334ce7e1119a55641c06f133d79c222d5ecde68f63aa040c86a3a50
//   - `1.0.0-doc-ide/` → raíz IDE `~/.gemini/antigravity-ide`:
//       12 `type` (BROWSER_SUBAGENT, CODE_ACTION, CONVERSATION_HISTORY,
//       ERROR_MESSAGE, GENERIC, KNOWLEDGE_ARTIFACTS, LIST_DIRECTORY,
//       PLANNER_RESPONSE, RUN_COMMAND, SYSTEM_MESSAGE, USER_INPUT, VIEW_FILE)
//       hash b49e1a48b5cc94dd4828625d58ebac9f5ec2fb2ee8a6c00c27caa348c20503ae
// Como el `schema_hash` (A1) es solo la forma (keys), cada hash COINCIDE con
// el de su raíz real en el host → la certificación es real (registrados en
// daemon.KnownSchemaHashes).

// Los valores (SINTÉTICOS):
//   desktop (`1.0.0-doc`):
//     - PLANNER_RESPONSE #1: input=100 output=50 cache_read=10, 1 tool_call
//     - PLANNER_RESPONSE #2: input=30  output=20 cache_read=5,  2 tool_calls
//     - CHECKPOINT (SYSTEM): input=5   output=0  cache_read=3
//     → total input=135, output=70, cache_read=18; tokens=205;
//       turns (líneas MODEL)=8; tool_calls=3.
//   ide (`1.0.0-doc-ide`):
//     - el transcript IDE real NO trae keys de tokens → tokens nil (ausentes);
//       turns (líneas MODEL)=7; tool_calls=1.

// Subagentes (v1.19, captura 2026-12-30 — archivos sintéticos):
//   - `1.0.0-subagents/` reproduce el enlace padre→hijo verificado en el host:
//     el directorio brain del PADRE contiene
//     `.system_generated/subagents/<hijo-uuid>.json` con
//     `conversationId = <hijo-uuid>` (el hijo tiene su propio
//     `brain/<hijo-uuid>/.system_generated/logs/transcript.jsonl`).
//     El fixture usa la forma desktop (mismo hash `9b8f729e…`) para padre
//     `aaaa1111-…` e hijo `cccc1111-…`; incluye además un enlace colgante
//     (`dddd1111-…`, sin directorio de sesión) que DEBE ignorarse. Se leen
//     `conversationId` (enlace verificado) y `subagentDescriptor.role`
//     (fallback `typeName`) SOLO como nombre LOCAL-ONLY del hijo
//     (`agent_locations.subagent`, v1.8/AG-4: la tabla local muestra
//     '<sesión> · <subagente> - <id-corto>'; jamás samples/attrs/--json).
//     `state` y `workspaceUris` nunca se proyectan. Enlaces
//     colgantes/ambiguos (dos padres reclaman el mismo hijo) dejan al hijo
//     como raíz SIN nombre (D6/X2/H2).
//   - Estado derivado (v1.19, AG-5): el transcript del HIJO termina con un
//     último paso `MODEL PLANNER_RESPONSE DONE` sin `tool_calls` (forma real
//     de una sesión terminada en el host) → `OK`/`turno_succeeded`; el del
//     PADRE termina en un paso de herramienta (`VIEW_FILE`) → no es un turno
//     confirmado, queda `OK`/`historica` (honesto).

// Metadatos laterales (v1.19, sintéticos — estructura verificada contra el host):
//   - `1.0.0-doc/agyhub_summaries_proto.pb`: conversación desktop
//     `aaaa1111-…` → título "Synthetic Desktop Session", workspace
//     `file:///c:/Users/demo/SyntheticProject` (→ `C:/Users/demo/SyntheticProject`).
//   - `1.0.0-doc-ide/agyhub_summaries_proto.pb`: conversación IDE
//     `bbbb1111-…` → título "Synthetic IDE Session", workspace
//     `file:///home/demo/synthetic-ide`.
//   - `1.0.0-doc/conversations/aaaa1111-….db`: SQLite con `gen_metadata`
//     (idx 0 slug `gemini-test-flash`; idx 1 slug vacío + display): gana la
//     última fila con slug no vacío → modelo `gemini-test-flash`. La sesión
//     IDE no tiene `.db` → modelo UNKNOWN (honesto).
// El coste NO está mapeado: `cost_source: none`. Los `.pb` opacos de
// conversaciones reales no tienen fixture (no son legibles).
