# Fixtures opencode — PLACEHOLDER (M1.5, §12 paso 7)

No hay fixtures todavía; se construyen junto al segundo harness (§12 paso 7).

A capturar contra instalación real (§9.1):

- Dump SQLite de `opencode.db` **post-1.2** (tablas `session`, `message`,
  `part`, `todo`, `permissions`, `projects`, `events`) — con un caso con
  `-wal` y `-shm` reales sobre BD viva (D2).
- Árbol legacy `storage/` **pre-1.2** (un JSON por session/message/part) para el
  manifiesto hermano `opencode-legacy` (§2.2).
- `manifest-expected.json` con las muestras golden (estado + confidence).
- Secretos falsos sembrados para el canario de privacidad (§9.2), con el
  barrido específico de `cursors`/`agent_id` (C4).

La ruta Windows (`%LOCALAPPDATA%\opencode`) es [A VERIFICAR contra la versión
instalada] — CI valida rutas por OS (§9.3).
