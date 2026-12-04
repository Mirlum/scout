# Fixtures (§9.1)

Fuente de verdad de los `[A VERIFICAR]` del diseño: un manifiesto con
`verify: pending` pasa a verificado cuando un fixture real de la versión
instalada valida la extracción completa. Hasta entonces, el harness reporta
estado **UNKNOWN con motivo `schema_unverified`** (§1.5).

```
testdata/fixtures/<harness>/<version>/...
```

Estructura por fixture (§9.1):

- transcript JSONL recortado y anonimizado (claude-code), dumps SQLite de
  `opencode.db` (dos generaciones: pre y post-1.2) y de `state.db` de hermes —
  **incluyendo un caso con `-wal` y `-shm` reales sobre BD viva (D2)** —,
  árboles `storage/` legacy, y un `manifest-expected.json` con las muestras
  (estado + confidence) que la extracción debe producir (golden).
- Los fixtures NUNCA contienen contenido real: se capturan contra instalaciones
  reales y se reescriben con el redactor; son métricas-only, naturalmente
  seguros.
- Los fixtures llevan **secretos falsos sembrados deliberadamente** (canario de
  privacidad, §9.2): el test verifica que NUNCA aparecen en el buffer ni en los
  logs, incluido un barrido específico de `cursors` y `agent_id` (C4) y el caso
  de línea malformada con secreto (D1).

Estado actual: **opencode implementado (§12 paso 3, v1.5)** — fixtures
reales-shape en `opencode/2.4.3/` con golden + canario + G1/G2/C4/drift; el
README de la carpeta detalla la procedencia y el generador determinista.
`claude-code/` sigue en placeholder (paso 7: documental hasta captura real,
`schema_unverified`); `hermes/` diferido al siguiente hito.
