# Fixture opencode canario — 2.4.3

Canario de privacidad opencode (§9.2 v1.5, C3): secretos FALSOS sembrados exactamente donde la realidad los puso — credential.value, account.access_token/refresh_token, session_share.secret, kv (JSON grande), content/text de messages y parts (state.input) — más el archivo service.json del data dir con password. El barrido del buffer (bytes crudos .db/-wal/-shm + volcado readonly de las 8 tablas + logs) NO debe encontrar NINGÚN marcador; la regla de carga (C3/m) rechaza todo manifiesto que los referencie.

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
