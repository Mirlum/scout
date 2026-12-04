# Carpeta placeholder: canary-privacy (M1.3, §12 paso 3 — ANTES de cualquier parser)

Caso canario de privacidad (§9.2): secretos falsos con formato realista
(`sk-…`, `mgf_…`, `Bearer …`), rutas personales y emails sembrados en sitios
inesperados. El test verifica que NUNCA aparecen en el buffer (`agents`,
`samples`, `cursors`, `sync_outbox`, `schema_observations`) ni en los logs del
proceso. Incluye semillas específicas para el barrido de `cursors` (columna
`fuente`) y `agent_id` (C4).
