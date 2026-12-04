# agentwatch

**agentwatch** es un observador local y de solo lectura de agentes de IA corriendo en harnesses locales (`claude-code`, `opencode`, `hermes`): un daemon por usuario + CLI con binario único estático en Go, sin red (ni siquiera loopback), que descubre sesiones, sigue su actividad en disco (JSONL/SQLite/JSON), y reporta estado (`OK`/`WARNING`/`CRITICAL`/`UNKNOWN`) dentro de un presupuesto de recursos medible. Los datos persistidos son métricas-only: rutas y slugs de proyecto se hashean con una clave local y el contenido de transcripciones se descarta en la etapa `redact`.

## Estado

**Hito 1 en construcción** — scaffold del repo (estructura, build y CI). Aún no hay lógica de negocio: el plan de construcción está en [`docs/DESIGN.md` §12](docs/DESIGN.md). El documento de diseño (v1.2) es la fuente de verdad de todo lo que se construye.

## Compilar

Requiere Go estable reciente (ver `go.mod`). En Linux/macOS:

```sh
make build        # bin/agentwatch (CGO_ENABLED=0)
make matrix       # los 5 targets de §8.3: windows/amd64, darwin/arm64, darwin/amd64, linux/amd64, linux/arm64
make test && make vet
```

En Windows (PowerShell, sin `make`):

```powershell
.\scripts\build.ps1 build
.\scripts\build.ps1 matrix
.\scripts\build.ps1 test
```

El binario responde `agentwatch --version` / `agentwatch version`.

## Documentación

- [`docs/DESIGN.md`](docs/DESIGN.md) — diseño técnico v1.2 del hito 1 (arquitectura, esquema SQLite, manifiestos, tests, plan de construcción).

## Notas del scaffold

- **Módulo:** el path del módulo Go es el placeholder `agentwatch` (ver `go.mod`). Si el repo se publica, reemplazar por `github.com/<org>/agentwatch` (y sus imports en `internal/...`).
- Los stubs de `internal/` están marcados con `// TODO(M1.x): ...` referenciando el paso del plan de construcción (§12) que los implementa.
- Los manifiestos embebidos en `internal/harness/manifest/manifests/` son **REAL v1.5** para `claude-code` y `opencode` (según §3.3 y §2.2); `hermes` sigue siendo placeholder `[A VERIFICAR]` (se construye en pasos 7+ del §12). Los fixtures de `claude-code` son documentales, marcados `schema_unverified` hasta captura real en un host con instalación.
- `testdata/fixtures/claude-code/` — **fixturados (paso 7, M1.5)**: documentales hasta captura real (`schema_unverified`); el README de la carpeta detalla procedencia y casos.
