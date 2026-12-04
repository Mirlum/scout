# Fixtures claude-code

Fuente: transcript JSONL en `~/.claude/projects/<proyecto>/<session-uuid>.jsonl`
(append-only; cursor por offset de archivo, watcher vigila el directorio
contenedor — §2.1). Estrategia: `jsonl_line_schema` (§3.1).

Estado: **placeholder** — se construyen en M1.3 (§12 paso 3). La carpeta
`0.0.0-placeholder/` muestra la estructura que tendrá cada fixture de versión
(`<version>/` real cuando se capture contra una instalación real).
