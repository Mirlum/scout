# Captura de sesión de Claude Code (para verificar el parser de Mirlum)

Herramienta reproducible para capturar una sesión **real** de Claude Code y
verificar el parser `jsonl_line_schema` de Mirlum contra el formato que
Claude Code escribe en `~/.claude/projects/<slug>/<session>.jsonl`.

El contenedor NO incluye ninguna clave. La clave entra por variable de entorno
en `docker run`. No se toca ni se guarda ningún secreto.

## Qué hace

- Construye un contenedor `node:20-bookworm-slim` con `@anthropic-ai/claude-code`.
- Ejecuta `claude -p "<PROMPT>"` en `/work/project` y deja la sesión en
  `~/.claude/projects` (montado en un volumen para extraerla).
- Dos modos:

| Modo | Variable | Base URL | Clave |
|---|---|---|---|
| **Mock** (sin clave, para validar el formato) | `USE_MOCK=1` | `http://127.0.0.1:8787` (mock interno) | `dummy` |
| **Real** (OpenCode Go) | — | `ANTHROPIC_BASE_URL` | `ANTHROPIC_API_KEY` |

El mock solo fija el **texto del modelo**; el fichero de sesión lo escribe
Claude Code y su formato es 100 % real. Sirve para verificar el ESQUEMA
(tipos de línea, `message.usage`, `message.id`, etc.), que es lo que el
parser consume.

## Construir

```powershell
docker build -t mirlum-claude-capture:latest .
```

## Captura con mock (sin clave)

```powershell
docker run --rm `
  -e USE_MOCK=1 `
  -e PROMPT="Crea un archivo hola.txt con el texto hola mundo" `
  -v "$env:TEMP\claude-capture-home:/root/.claude" `
  -v "$PWD\project:/work/project" `
  mirlum-claude-capture:latest
```

La sesión queda en `$env:TEMP\claude-capture-home\projects\<slug>\<session>.jsonl`.

## Captura real (OpenCode Go)

```powershell
docker run --rm `
  -e ANTHROPIC_BASE_URL="https://opencode.ai/zen/go" `
  -e ANTHROPIC_API_KEY="<TU_CLAVE_OPENCODE_GO>" `
  -e ANTHROPIC_MODEL="qwen3.7-max" `
  -e PROMPT="Lista los archivos del directorio actual" `
  -v "$env:TEMP\claude-capture-home:/root/.claude" `
  -v "$PWD\project:/work/project" `
  mirlum-claude-capture:latest
```

Notas:
- `ANTHROPIC_API_KEY` envía la cabecera `x-api-key` (lo que espera OpenCode
  Go); `ANTHROPIC_AUTH_TOKEN` enviaría `Authorization: Bearer` (no usar con Go).
- `ANTHROPIC_BASE_URL` **sin** `/v1` (Claude Code añade `/v1/messages`).
- El modelo debe ser compatible con Anthropic Messages en tu plan Go
  (consulta el catálogo; `qwen3.7-max` es un ejemplo).
- El contenedor corre como root: `--dangerously-skip-permissions` está
  deshabilitado, así que usa un prompt de solo lectura o añade un usuario
  no-root si necesitas tool use.

## Verificar el hash del schema

La verificación queda cubierta por dos vías:
- El test `TestCapturaRealClaudeCodeVerificada` (en
  `internal/harness/parse/jsonl_captura_real_test.go`) escanea el fixture
  commiteado y aserta `schema_hash`, `SchemaKnown`, `UnknownLines == 0` y
  `ParseErrors == 0`.
- Con el hash registrado en `daemon.KnownSchemaHashes`, `mirlum doctor`
  reporta "schema verificado" para una sesión real que coincida.

Para una captura NUEVA (otra versión de claude-code), calcula el hash del
schema escaneando el dir con el mismo pipeline (véase el helper
`jsonlScanDir` de `internal/harness/parse/jsonl_scan_test.go`) y regístralo en
`daemon.KnownSchemaHashes` si el shape es estable.

## Fixture commiteado

La captura real de la verificación 2026-12-15 vive en
`testdata/fixtures/claude-code/2.1.347-capture/`, con su test en
`internal/harness/parse/jsonl_captura_real_test.go`.
