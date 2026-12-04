# Fixture opencode doble-mundo — 2.4.3

Doble mundo v1/v2 (O3): las tablas congeladas session/message/part contienen LOS MISMOS ids ses_ que v2 (23 filas v1) — unir v1+v2 duplicaría; el parser lee SOLO v2 (C4). Test de regresión de no-duplicación.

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
  determinista; no requiere la BD del host).
- **Golden:** manifest-expected.json (regenerable con AGENTWATCH_GOLDEN_UPDATE=1).
