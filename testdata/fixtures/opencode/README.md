# Fixtures opencode — REALES-shape (§12 paso 3, v1.5)

Implementados con la estrategia `sqlite_table_scan` (§3.1 v1.5). Los shapes
provienen del análisis READ-ONLY del `opencode.db` REAL del host
(`~/.local/share/opencode`, opencode **2.4.3** — O1–O7); el contenido es 100 %
sintético/anonimizado (detalles en el README de cada caso).

Casos en `2.4.3/` (§9.1/§9.2):

| Caso | Cubre |
|---|---|
| `bd-viva/` | BD viva en WAL: datos SOLO en `-wal` (sin checkpoint) + `-shm` — el lector `mode=ro` debe verlos (O7/D2). Golden completo (58 sesiones, estados E1). |
| `doble-mundo/` | Tablas v1 congeladas + v2 con los MISMOS ids `ses_` (O3) → regresión de no-duplicación (C4) y R14 (agregados solo desde columnas `session_v2`). |
| `harness-cerrado/` | `-wal` SIN `-shm` (G2): UNKNOWN `source_unreadable` + reintento diferido; jamás crear/recuperar el `-shm`. Comportamiento de modernc fijado por test (crea el `-shm` en ro: por eso fail-closed). |
| `schema-drift/` | Columna CRÍTICA `idle_outcome` ausente → UNKNOWN `schema_drift`; opcional `tokens_cache_write` ausente → campo vacío (C1). |
| `canario/` | Secretos falsos en `credential.value`, `account.*_token`, `session_share.secret`, `kv` (JSON grande), content de messages/parts y `service.json` password (C3 ampliado §9.2) — el barrido buffer+logs no debe encontrar NADA. |

- **Golden:** `manifest-expected.json` por caso (estado + confidence incluidos);
  regenerable con `AGENTWATCH_GOLDEN_UPDATE=1`.
- **Generador:** `gen/gen.go` — `go run testdata/fixtures/opencode/gen/gen.go`
  (sintético, determinista, sin acceso al host).
- El manifiesto `opencode.yaml` (REAL v1.5, §3.3) valida la extracción contra
  estos fixtures; el hash del schema observado alimenta
  `schema_observations`/`schema_unverified` (A1/§9.5).
