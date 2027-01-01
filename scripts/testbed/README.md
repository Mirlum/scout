# Testbed interactivo: Scout + Claude Code en un contenedor

Contenedor para **probar de punta a punta** que Scout observa sesiones reales
de Claude Code: adentro corre el daemon de Scout en background y vos usás
`claude` interactivamente. Mismo patrón de seguridad que `scripts/capture`:
la imagen NO incluye claves — entran por variable de entorno en `docker run`.

## Construir

El binario de Scout se compila desde el repo (Linux estático, `CGO_ENABLED=0`)
y se copia a la imagen. El contexto de build es `scripts/` (así el Dockerfile
reutiliza `capture/mock.js`):

```powershell
# 1. Binario linux de scout (desde la raíz del repo)
$env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go build -trimpath -ldflags "-s -w" -o scripts/testbed/scout-linux ./cmd/scout
$env:GOOS=''; $env:GOARCH=''; $env:CGO_ENABLED=''

# 2. Imagen (contexto = scripts/, dockerfile = testbed/Dockerfile)
docker build -f scripts/testbed/Dockerfile -t scout-testbed:latest scripts
```

Repetí el paso 1 después de cada cambio en el código de Scout.

## Ejecutar (interactivo)

### Modo mock (sin clave — valida el circuito completo)

```powershell
docker run --rm -it `
  -e USE_MOCK=1 `
  -v scouttb-claude:/root/.claude `
  -v scouttb-scout:/root/.local/share/scout `
  scout-testbed:latest
```

El mock responde con texto fijo; las sesiones que escribe Claude Code son
100 % reales (las escribe Claude Code, no el mock). Sufen para probar todo el
circuito: sesiones, esquema, estados, doctor.

### Modo real (clave OpenCode Go / Anthropic)

```powershell
docker run --rm -it `
  -e ANTHROPIC_BASE_URL="https://opencode.ai/zen/go" `
  -e ANTHROPIC_API_KEY="<TU_CLAVE>" `
  -e ANTHROPIC_MODEL="<MODELO_COMPATIBLE>" `
  -v scouttb-claude:/root/.claude `
  -v scouttb-scout:/root/.local/share/scout `
  scout-testbed:latest
```

Notas (iguales que capture): `ANTHROPIC_API_KEY` envía `x-api-key` (lo que
espera OpenCode Go); `ANTHROPIC_BASE_URL` **sin** `/v1`.

Los volúmenes nombrados persisten entre ejecuciones:
- `scouttb-claude` → `/root/.claude` (sesiones de claude-code + config con
  restore automático de `.claude.json` desde backup).
- `scouttb-scout` → `/root/.local/share/scout` (buffer de Scout: sesiones,
  ocurrencias, huellas).

Para empezar de cero: `docker volume rm scouttb-claude scouttb-scout`.

## Flujo de prueba dentro del contenedor

El entrypoint arranca el daemon de Scout en background (log:
`/tmp/scout-watch.log`). Dentro:

```text
claude                 # sesión interactiva (o: claude -p "creá hola.txt")
scout status           # ¿ve las sesiones? (sección ── SESSIONS ──)
scout --live           # vista en vivo
scout doctor           # diagnóstico (incluye el grupo definitions)
scout definitions      # descubrimiento de definiciones
```

El testbed siembra `~/.config/scout/scout.toml` con
`reconcile_interval = "10s"`: las sesiones que creás con `claude` aparecen en
`scout status` en ~10 s SIN hacer nada (el daemon de producción usa 60 s).
Como el daemon ya corre, `scout watch --once` NO hace falta (y fallaría: el
lock C2 pertenece al daemon vivo — eso es el candado funcionando).

Estados: con el daemon corriendo, las sesiones salen `OK`/salud real; sin
daemon, `UNKNOWN (scout daemon stopped)`.

## Qué prueba este testbed

- Parser de claude-code contra sesiones ESCRITAS por claude real (cualquier
  versión — comparable con el fixture 2.1.347 de `scripts/capture`).
- Ciclo daemon → buffer → `status`/`--live` en Linux (XDG:
  `~/.local/share/scout`, `~/.config/scout`).
- `doctor` en un entorno limpio (sin supervisiones instaladas).