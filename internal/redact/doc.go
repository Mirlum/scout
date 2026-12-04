// Package redact aplica la política de redacción (§6.2): allowlist cerrada
// declarada en el manifiesto, hash local HMAC-SHA256 con la clave de
// <datadir>/hash.key para rutas/slugs de proyecto, y redactor de patrones
// (segunda barrera, R4-like). El contenido muere aquí y nunca avanza. Errores
// de parseo seguros (D1: offset/hash, jamás la línea cruda) y marcador de
// rotación de clave (R8: hash_key_rotated).
package redact
