# Fixture opencode bd-viva — 2.4.3

BD viva en WAL con los datos SOLO en -wal (nunca checkpointeada: wal_autocheckpoint=0 y una conexión viva bloquea el checkpoint de última conexión) y -shm presente: el lector mode=ro debe ver TODO el mundo (O7/D2). Cardinalidad ≈ real en estructura y proporción (58 sesiones: 13 raíces + 45 subagentes; ~3.3k mensajes; ~0.9k parts — reducida ~2x del host para un fixture ligero).

## Procedencia (§9.1)

- **Origen de los shapes:** análisis READ-ONLY del opencode.db REAL del host de
  desarrollo (~/.local/share/opencode), versión de opencode **2.4.3**
  (leída de session_v2.version). FECHA: 4 de diciembre de 2026.
- **Contenido:** 100 % sintético y anonimizado. ANONIMIZADO: slugs, títulos,
  directorios y worktrees → "<REDACTADO>"/sintéticos; jamás contenido real de
  mensajes (content/text es texto sintético etiquetado); emails sintéticos en
  .invalid. REALISTA (son métricas, permitido): ids ses_/msg_ con formato real,
  tokens/costos numéricos, timestamps epoch-ms, model JSON con variant.
- **Cardinalidad aproximada al host:** 58 sesiones (13 raíces + 45 hijos con
  parent_id, D6), ~3.3k session_message, ~0.9k session_part, project (2),
  migration (65) y __drizzle_migrations (6) (O4).
- **Mecánica WAL:** generado con una conexión viva que impide el checkpoint de
  última conexión (y wal_autocheckpoint=0 durante el seed) → los commits viven
  SOLO en opencode.db-wal (O7: el lector debe ver el WAL; jamás checkpoint
  forzado).
- **Regeneración:** `go run testdata/fixtures/opencode/gen/gen.go` (sintético,
  determinista; no requiere la BD del host). Matiz sobre "determinista":
  cierto para el CONTENIDO LÓGICO (mismas filas, ids y métricas en cada
  regeneración), NO a nivel de BYTES del `-wal` — el header del WAL lleva un
  salt aleatorio que SQLite escribe al crearlo, así que dos regeneraciones
  producen WALs que difieren byte a byte (comparar por contenido, no por hash).
- **Golden:** manifest-expected.json (regenerable con AGENTWATCH_GOLDEN_UPDATE=1).
