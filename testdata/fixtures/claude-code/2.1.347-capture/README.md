# Captura REAL claude-code 2.1.347 — verificada (§12 paso 7)

Captura REAL de una sesión de claude-code 2.1.347 (backend **mock** Anthropic, 2026-12-15). El formato de sesión es el que escribe Claude Code; el mock solo fija el **texto del modelo**, no altera la estructura del transcript JSONL.

Fichero: `48409e55-8878-44ae-837e-5bc2dfcd2f31.jsonl` (nombre conservado de la captura).

- Sin datos personales ni secretos (token "dummy"; sin `oc_sk`/`sk-ant`/`Bearer`/`x-api-key` en los blobs).
- Hash del esquema observado: `3876ed146c55a761a4174c23101482f6745e4107b86ab57275d4ae574fc02881` (registrado en `internal/daemon/pipeline.go`, `KnownSchemaHashes`).
- Los 8 tipos de bookkeeping nuevos (`api-request-route`, `queue-operation`, `atis-latch`, `last-prompt`, `cost-state`, `api-request-shape`, `api-request-blob`, `api-request`) entran en `known_discarded` del manifiesto `claude-code.yaml` → `unknown_lines == 0`.
- Siguen DOCUMENTALES (sin captura real): los caminos de `subagents/`, `tool_use`/`tool_result` y `resume`.
