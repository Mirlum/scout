# resume — el resume REABRE el mismo archivo (H5)

**Sin registro terminal:** no hay entrada de "resultado final"; el archivo
simplemente deja de crecer y al hacer resume se REABRE el MISMO archivo
(mismo session-uuid) — el JSONL abarca DÍAS.

Este fixture tiene dos segmentos con timestamps a ~13 días de distancia
(2026-11-18 → 2026-12-01, el segundo 30 s antes del "now" congelado del
golden):

- `turns` = 2 y tokens = suma de AMBOS turnos (el cursor por archivo-inodo
  continúa; TestResumeCursorContinua valida la continuación por partes).
- `first_seen`/`last_seen` del agente abarcan días (span ≥ 12 días).
- Estado: OK/`actividad_reciente` (el único caso con actividad dentro del
  umbral de 90 s; los demás casos derivan OK/historica).
- "Terminado" solo significa "hace > threshold que no crece" (mtime — llega
  del watcher en el paso 4).

Schema documental NO observado en disco: `schema_unverified` hasta captura
real (§9.3, nota honesta).
