# Fixtures hermes — PLACEHOLDER (post-opencode; construcción diferida, §12)

No hay fixtures todavía; hermes entra después de claude-code y opencode
(decisión del propietario, §12).

A capturar contra instalación real (§9.1):

- Dump SQLite de `~/.hermes/state.db` — con un caso con `-wal` y `-shm`
  reales sobre BD viva (D2). El schema de tablas es **[A VERIFICAR]**; hasta
  que un fixture real valide los mapeos del manifiesto, el estado es UNKNOWN
  con motivo `schema_unverified` (§1.5).
- `manifest-expected.json` con las muestras golden (estado + confidence).
- Secretos falsos sembrados para el canario de privacidad (§9.2). agentwatch
  JAMÁS lee `~/.hermes/.env` ni `config.yaml` (§6.2) — no sembrar nada en
  esas rutas: los manifiestos no las declaran.
