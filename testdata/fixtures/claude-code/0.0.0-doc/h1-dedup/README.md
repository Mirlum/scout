# h1-dedup — deduplicación del usage por message.id (H1, CRÍTICO)

Un turno API se escribe como N líneas `assistant` consecutivas (una por
bloque de stream) y TODAS repiten el `usage`; los contadores se finalizan al
completar el turno. Aquí el MISMO `message.id` aparece en 3 líneas con usage
que evoluciona (in 100→200→300, out 10→20→30, cache_read 5→6→7,
cache_creation 1→2→3):

- **Aserción estrella:** tokens = 330 (300+30, ÚLTIMO valor gana) — la suma
  naive prohibida daría 660 y multiplica por el nº de bloques (error de
  orden de magnitud, H1).
- `turns` = 1 (un turno API = N líneas, dedupadas por `message.id`).
- Entre pasadas el estado dedup es ACUMULADO por fuente: un delta que parte
  el turno entre dos pasadas sigue deduplicando correcto (TestStreamingOffset).

Schema documental NO observado en disco: `schema_unverified` hasta captura
real (§9.3, nota honesta).
