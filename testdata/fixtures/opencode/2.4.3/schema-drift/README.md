# Fixture opencode schema-drift — 2.4.3

Schema drift (C1): session_v2 SIN idle_outcome (columna CRÍTICA) y SIN tokens_cache_write (opcional → campo vacío, sin drift). El plan de lectura marca el crítico faltante → UNKNOWN schema_drift; el hash del schema difiere del de bd-viva (también schema_unverified: la precedencia es schema_drift).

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
