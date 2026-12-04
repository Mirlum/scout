# Fixture placeholder: 0.0.0-placeholder (M1.3, §12 paso 3)

Cada fixture real de una versión de claude-code contendrá (§9.1, §9.2):

| Carpeta | Contenido |
|---|---|
| `transcript/` | Transcript JSONL recortado y anonimizado (`<session-uuid>.jsonl`) con entradas de usage/model reales reescritas, **secretos falsos sembrados** en sitios inesperados (attrs, nombres de archivo) y un `manifest-expected.json` con las muestras golden (estado + confidence). |
| `canary-privacy/` | Caso canario de privacidad (§9.2): secretos falsos con formato realista (`sk-…`, `mgf_…`, `Bearer …`), rutas personales y emails sembrados; el test verifica que NUNCA aparecen en el buffer (`agents`, `samples`, `cursors`, `sync_outbox`, `schema_observations`) ni en los logs. Incluye semillas específicas para el barrido de `cursors` (columna `fuente`) y `agent_id` (C4). |
| `malformed-line/` | Transcript con una línea malformada que contiene un secreto sembrado y hace fallar el parseo: aserción de que el secreto NO aparece en ningún log del proceso — los errores de parser registran offset/hash de posición, jamás la línea cruda (D1, §6.2). |
