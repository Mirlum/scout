# agentwatch

**agentwatch** es un observador local y de solo lectura de agentes de IA corriendo en harnesses locales (`claude-code`, `opencode`, `hermes`): un daemon por usuario + CLI con binario único estático en Go, sin red (ni siquiera loopback), que descubre sesiones, sigue su actividad en disco (JSONL/SQLite/JSON), y reporta estado (`OK`/`WARNING`/`CRITICAL`/`UNKNOWN`) dentro de un presupuesto de recursos medible. Los datos persistidos son métricas-only: rutas y slugs de proyecto se hashean con una clave local y el contenido de transcripciones se descarta en la etapa `redact`.

## Estado

**Hito 1 (paso 6 del §12 — cierre del hito):** pipeline completo (redact → aggregate → store WAL) + CLI funcional (`status`/`doctor`/`export`/`watch`), parsers opencode (REAL, verificado contra el host) y claude-code (documental, `schema_unverified` hasta captura real), `resbudget` (§9.4, aserción DUAL R9) y CI en las 3 plataformas con las verificaciones por plataforma del §9.3. `hermes` queda para el siguiente hito del propietario. El documento de diseño (v1.5) es la fuente de verdad de todo lo que se construye.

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

- [`docs/DESIGN.md`](docs/DESIGN.md) — diseño técnico v1.5 del hito 1 (arquitectura, esquema SQLite, manifiestos, tests, plan de construcción, criterio de éxito §13).

## Criterio de éxito (§13, medido)

> "agentwatch status muestra agentes reales de los harnesses seleccionados en menos de un segundo, dentro del presupuesto de recursos, en las tres plataformas windows, mac y linux."

Dos caminos (A4): **caliente** (criterio de éxito, < 1 s leyendo el buffer con daemon vivo) y **frío** (objetivo < 30 s con barrido one-shot sobre hasta 1000 sesiones). Los tests `TestCriterio13CaminoCaliente`/`TestCriterio13CaminoFrio` (`internal/cli`) miden `status` end-to-end con 1000 sesiones-raíz + hijos; `TestResourceBudget` (`internal/resbudget`) mide el presupuesto de recursos sobre el binario REAL como subproceso, con aserción DUAL (margen relativo contra línea base del mismo runner + capes absolutos configurables en config/env, R9). `make test-budget` / `make criterio13`.

### Números medidos — Windows (host de desarrollo, 5/12/2026)

| Medición | Valor | Referencia |
|---|---|---|
| §13 camino caliente | **43 ms** (1000 raíces + 2000 hijos anidados, 9000 muestras; mejor de 3) | < 1 s ✓ |
| §13 camino frío | **11.8 s** (1000 sesiones × 100 líneas JSONL, sin buffer) | objetivo < 30 s ✓ |
| resbudget bases del runner | minimal 12 MB · media-escala 18-24 MB · árbol vacío (ref. §9.4) 12 MB | — |
| resbudget A: one-shot (100 sesiones × 200 líneas) | RSS pico 25-34 MB en ~1 s | cap 50 MB ✓ |
| resbudget C: reposo 15 s | CPU 0.10-0.21 % de un núcleo; RSS estable (delta ≈ 0) | cap 1 % ✓ |
| resbudget B: tormenta 15 s (debounce P4 activo) | CPU 0.10-0.61 %; RSS ≤ 20 MB | cap 2 % ✓ |
| resbudget D: corrida con ciclos | RSS mínima por ciclo estable (delta < 5 MB; heap live plano por gctrace) | ✓ |

CI re-mide TODO esto por plataforma (windows/macos/ubuntu, pasos con `-v`); los números de CI quedan en el log del job `test` y la línea base del runner se registra en cada corrida (R9).

### Hallazgo del presupuesto a la escala completa del generador §9.4 (RESUELTO, v1.5)

A la escala COMPLETA del generador de §9.4 (50 proyectos × 20 sesiones × 2000 líneas ≈ 594 MB JSONL, 1000 sesiones), el presupuesto **RSS pico < 50 MB NO se sostenía** (medido en Windows, 2b1aada): pico del one-shot ≈ **775 MB**, residente estable ≈ **89 MB**. Diagnóstico (heap profile + gctrace): NO era fuga (heap live plano durante los ciclos) — eran TRES costes de escalado del **estado de dedup H1**, todos corregidos (v1.5, decisión del propietario: optimizar el estado):

1. **`DedupStateStore.Save` en streaming** — el `marshalIndent` anterior serializaba TODO el árbol en memoria (~517 MB asignados por Save a escala). Ahora escribe las fuentes una a una sobre un writer buffered: **211 ms y 36 MB asignados por Save** a la misma escala (benchmark `BenchmarkDedupSaveEscala94`), formato versionado v2 sin perder compatibilidad de lectura.
2. **Buckets de mapa Go que no encogen** — la consolidación FIFO (delete) NO devuelve la memoria de los buckets: 1000 fuentes con buckets de 1000 entradas retenían ~100 MB para 257 entradas vivas cada una (factor dominante del residente). Tras cada consolidación el mapa se RECONSTRUYE (`rebuildUsage`).
3. **Cap GLOBAL a escala Store** — el cap por fuente (512) deja el total creciendo linealmente con el nº de fuentes: `aggregate.dedup_state_total_cap` (default 32768) consolida bajo presión las fuentes MENOS recientemente activas hasta su ventana caliente; los totales siguen EXACTOS (viven en `__consolidated__` y, para las deltas, en la última muestra persistida, §6.1/C5).

Además se corrigió un **defecto del paso 4** detectado en la auditoría: `Ingest` persistía el estado bajo la clave rel del parser y `State()` lo buscaba con la clave fuente-segura del cursor — el estado NUNCA se reencontraba entre pasadas y los acumulados de sesión se perdían en cada ciclo. Ahora el estado viaja con su cursor (rekey en el wiring; formato v2; el v1 legado se descarta al cargar).

Números ANTES → DESPUÉS a la escala completa §9.4 (Windows, mismo runner, `AGENTWATCH_RESBUDGET_SCALE=1/1`):

| Métrica (§9.4 completo, 1000 sesiones) | ANTES (2b1aada) | DESPUÉS (v1.5) |
|---|---|---|
| A: one-shot, RSS pico | 775.2 MB | **40.1 MB** |
| A: one-shot, duración/corrida | 16.5 s | 15.4 s |
| C: reposo, RSS estable | 88.0→88.6 MB | 34.5→33.0 MB |
| B: tormenta, RSS pico | 88.6 MB | **35.7 MB** |
| D: 2 ciclos, RSS mínima por ciclo | 38.1→40.3 MB | 29.7→30.1 MB (delta 0.45 MB) |
| RSS pico global | 775.2 MB | **40.1 MB** (cap 50 MB ✓, margen relativo ×1.25 ✓) |
| `DedupStateStore.Save` (1000 fuentes × 257k entradas) | 777.7 ms · 516.9 MB asignados | 211.4 ms · 36.4 MB asignados |

El escalado quedó PLANO: el pico a media escala del árbol (39.6 MB) es prácticamente el mismo que a escala completa — el coste restante es el escaneo, no el estado. La CI ejecuta el presupuesto a la ESCALA COMPLETA (`AGENTWATCH_RESBUDGET_SCALE=1/1` en ci.yml), con la aserción DUAL intacta (R9): margen relativo ×1.25 contra la base media-escala del mismo runner + cap absoluto 50 MB.

## Notas del scaffold

- **Módulo:** el path del módulo Go es el placeholder `agentwatch` (ver `go.mod`). Si el repo se publica, reemplazar por `github.com/<org>/agentwatch` (y sus imports en `internal/...`).
- Los stubs de `internal/` están marcados con `// TODO(M1.x): ...` referenciando el paso del plan de construcción (§12) que los implementa.
- Los manifiestos embebidos en `internal/harness/manifest/manifests/` son **REAL v1.5** para `claude-code` y `opencode` (según §3.3 y §2.2); `hermes` sigue siendo placeholder `[A VERIFICAR]` (se construye en pasos 7+ del §12). Los fixtures de `claude-code` son documentales, marcados `schema_unverified` hasta captura real en un host con instalación.
- `testdata/fixtures/claude-code/` — **fixturados (paso 7, M1.5)**: documentales hasta captura real (`schema_unverified`); el README de la carpeta detalla procedencia y casos.
