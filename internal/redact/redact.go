package redact

// TODO(M1.2, §12 paso 2 — ANTES de cualquier parser): las 3 capas de §6.2:
//  1. Allowlist cerrada: solo los campos de `allow` del manifiesto sobreviven.
//  2. Hash local: campos declarados en `hash: [project_slug]` →
//     project_hash = HMAC-SHA256(valor, clave_local) truncado (hex 16 bytes);
//     clave de 32 bytes con crypto/rand en <datadir>/hash.key (0600 / ACL
//     restrictiva); nunca en buffer, logs ni outbox; huella meta.hash_key_id
//     para detectar mismatch/rotación (R8).
//  3. Redactor de patrones: sk-…, mgf_…, Bearer …, rutas con usuario doméstico,
//     emails → [redacted].
// NUNCA se persiste: contenido de transcript, args/resultados de tools, rutas
// absolutas en claro en cursors.fuente o agent_id (C4), líneas crudas en
// errores de parser (D1). El canario de privacidad (§9.2) barre todo esto.

// Redactor es el stub del redactor del pipeline.
type Redactor struct{}
