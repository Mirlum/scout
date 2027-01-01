// Fixture codex (0.180.0) — REAL-SHAPE generado por el binario real de Codex
// CLI 0.180.0 (contenedor, 2026-12-31) contra un mock local de la Responses
// API (el mock solo sustituye la respuesta del modelo; el formato del rollout
// lo escribe Codex). Valores SINTÉTICOS: el saneador reemplazó todo texto/id/
// token por placeholders conservando EXACTAMENTE las claves y tipos de cada
// registro.
//
// `0.180.0-rollout/`:
//   - sessions/2026/11/08/rollout-2026-11-08T09-12-44-11111111-2222-4333-8444-555566667777.jsonl
//     14 líneas con la forma real de un turno completo:
//       session_meta (id/session_id, cwd, cli_version, model_provider, source,
//         base_instructions, context_window, git, ...)
//       event_msg/task_started
//       response_item/message (developer, user)
//       world_state
//       turn_context (model, cwd, approval/sandbox policy)
//       event_msg/thread_settings_applied
//       response_item/message (assistant)
//       event_msg/item_completed x2 (UserMessage, AgentMessage)
//       token_usage_record (usage/turn_token_usage/thread_token_usage)
//       event_msg/token_count (info.total_token_usage/last_token_usage)
//       event_msg/task_complete (sin error → turno_succeeded)
//   - state_5.sqlite: SQLite mínimo con la tabla `threads` (id, rollout_path,
//     cwd, model, title, ...) y UNA fila para el hilo del fixture:
//     title = "Synthetic Codex Session Title" (LOCAL-ONLY), model de la BD
//     "codex-state-model" (el del rollout, codex-test-model, tiene prioridad).
//
// Esperado en el golden: tokens input=100 output=50 cache_read=10 total=150;
// turns=1; tool_calls=0; model=codex-test-model; workspace=/home/dev/demo;
// title=Synthetic Codex Session Title; estado OK/turno_succeeded.
// Schema hash: ed3ed915e351f344c86085467edd37b080a441dfd8f7a92bcf3734a48f45edae
// (registrado en daemon.KnownSchemaHashes).
//
// Notas honestas: los rollouts comprimidos (*.jsonl.zst, compresión opcional
// de Codex tras 7 días) se omiten; el fixture no incluye tool calls (esas
// claves se toleran y se cuentan sin certificar hash hasta una captura real).
