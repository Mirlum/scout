# Fixture opencode harness-cerrado — 2.4.3

Harness cerrado (G2): -wal presente SIN -shm (copia de bd-viva sin el sidecar). El comportamiento ELEGIDO de la estrategia es fail-closed: NO se intenta abrir; UNKNOWN source_unreadable + reintento diferido; PROHIBIDO crear/recuperar el -shm (sería escribir en el árbol del harness); los datos del WAL jamás se reportan como frescos. [COMPORTAMIENTO FIXADO por el test TestG2, sondeo en COPIA temporal — verificado en el host 2026-12-04]: modernc.org/sqlite con mode=ro directo sobre -wal sin -shm ABRE la BD, CREA el -shm (recuperación del wal-index) y LEE los datos del WAL — escribiría en el árbol del harness y enmascararía el estado de harness cerrado; el C-SQLite upstream devolvería SQLITE_READONLY_RECOVERY (diferencia específica del driver, re-verificada por CI en las 3 plataformas).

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
