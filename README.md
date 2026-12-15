# Mirlum

**Mirlum** es un observador local y de solo lectura de agentes de IA corriendo en harnesses locales (`claude-code`, `opencode`, `hermes`): un daemon por usuario + CLI con binario único estático en Go, sin red (ni siquiera loopback), que descubre sesiones, sigue su actividad en disco (JSONL/SQLite/JSON), y reporta estado (`OK`/`WARNING`/`CRITICAL`/`UNKNOWN`) dentro de un presupuesto de recursos medible. Los datos persistidos son métricas-only: rutas y slugs de proyecto se hashean con una clave local y el contenido de transcripciones se descarta en la etapa `redact`.

## Estado

**Hito 1 (paso 6 del §12 — cierre del hito):** pipeline completo (redact → aggregate → store WAL) + CLI funcional (`status`/`doctor`/`export`/`watch`), parsers opencode (REAL, verificado contra el host) y claude-code (documental, `schema_unverified` hasta captura real), `resbudget` (§9.4, aserción DUAL R9) y CI en las 3 plataformas con las verificaciones por plataforma del §9.3. `hermes` queda para el siguiente hito del propietario. Post-hito: `mirlum install`/`uninstall` (Opción A: el binario ES el instalador — instalación y desinstalación por USUARIO sin elevación, §1.4). El documento de diseño ([`docs/DESIGN.md`](docs/DESIGN.md), v1.12) es la fuente de verdad de todo lo que se construye.

## Compilar

Requiere Go estable reciente (ver `go.mod`). En Linux/macOS:

```sh
make build        # bin/mirlum (CGO_ENABLED=0)
make matrix       # los 5 targets de §8.3: windows/amd64, darwin/arm64, darwin/amd64, linux/amd64, linux/arm64
make test && make vet   # suite serializada (-p 1): sin contención entre paquetes
```

En Windows (PowerShell, sin `make`):

```powershell
.\scripts\build.ps1 build
.\scripts\build.ps1 matrix
.\scripts\build.ps1 test
```

El binario responde `mirlum --version` / `mirlum version`.

## Instalar

**Vía recomendada: `mirlum install`** — el binario ES el instalador (Opción A). Compila y corre:

```powershell
.\scripts\build.ps1 build        # bin\mirlum.exe (Windows)
```

```powershell
.\bin\mirlum.exe install
```

```sh
make build && ./bin/mirlum install   # Linux/macOS
```

Lo que hace (idempotente; **por USUARIO, §1.4 del diseño: NUNCA un servicio del sistema que pida elevación**):

1. Copia el binario en ejecución a la carpeta del usuario: `%LOCALAPPDATA%\mirlum-bin\mirlum.exe` (Windows) / `~/.local/bin/mirlum` (Linux/macOS). Reemplaza si el origen es más nuevo; error claro si el binario está en uso (¿daemon corriendo desde ahí?).
2. Añade esa carpeta al **PATH del usuario** (HKCU\Environment en Windows vía registro, sin `[Environment]::SetEnvironmentVariable` ni elevación; línea anotada `# mirlum (install)` en el rc del shell en POSIX). No duplica si ya está.
3. Crea el **arranque automático del USUARIO con SUPERVISIÓN** (Encargo 6: el daemon no muere en silencio — si muere de forma abrupta, se relanza solo):
   - Windows: tarea programada `schtasks /Create /TN mirlum /TR "<ruta>mirlum.exe watch" /SC ONLOGON /RL LIMITED` — **sin `/RU SYSTEM`, nunca elevación**; el comando va como argv-lista, nunca interpolación de shell. Tras crearla, la definición de la tarea (XML de `schtasks`) se re-registra con la SUPERVISIÓN: repaso del trigger cada 1 min (el que relanza al daemon muerto — medido que un exit code ≠ 0 NO dispara `RestartOnFailure`), `RestartOnFailure 3×1m` (fallos de arranque), sin tope de 72 h (`ExecutionTimeLimit PT0S`), `IgnoreNew`, arranque con batería. En hosts donde `schtasks /SC ONLOGON` se deniega a un usuario estándar (medido: "Access is denied"), cae a `Register-ScheduledTask` con trigger `-AtLogOn` de TU usuario y las mismas settings; sin elevación.
   - Linux: unidad `systemd --user` en `~/.config/systemd/user/mirlum.service` con `Restart=on-failure` + `RestartSec=5s` + `systemctl --user daemon-reload` + `enable --now`. Sin systemd --user disponible → warning honesto con los pasos manuales (la unidad queda escrita).
   - macOS: LaunchAgent en `~/Library/LaunchAgents/com.mirlum.plist` (RunAtLoad + KeepAlive con **reinicio al fallar**: `SuccessfulExit=false` — launchd relanza el daemon si terminó con exit ≠ 0; una salida limpia NO se repite) + `launchctl load`.
4. Imprime un resumen accionable y sugiere `mirlum doctor`. **Consulta la supervisión con `mirlum service status`** (úNICO comando nuevo del Encargo 6): ¿hay supervisión instalada con reinicio automático? ¿está vivo el daemon? ¿hace cuánto cayó (est. por la última escritura del buffer)?

Flags: `--no-task` (solo binario+PATH), `--run-now` (lanza el primer `watch` en background tras instalar). Regla transversal: **jamás elevación** — Mirlum se instala solo por usuario; si algo pidiera admin (p. ej. el PATH de sistema), es error con la alternativa manual.

Después: **cierra y reabre el terminal** para que el PATH nuevo surta efecto, y corre `mirlum watch --once` + `mirlum status`.

### Pasos manuales (alternativa documentada)

### Windows (PowerShell)

```powershell
New-Item -ItemType Directory -Force "$env:LOCALAPPDATA\mirlum-bin" | Out-Null
Copy-Item bin\mirlum.exe "$env:LOCALAPPDATA\mirlum-bin\"
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$env:LOCALAPPDATA\mirlum-bin", "User")
```

Abre una ventana nueva de PowerShell para que el PATH actualizado surta efecto. Alternativa: no tocar el PATH y usar el binario con ruta relativa (`.\bin\mirlum.exe status`).

Primera corrida:

```powershell
mirlum watch --once   # escaneo único: descubre harnesses, extrae una pasada y escribe el buffer
mirlum status         # estado de los agentes
```

**Residente como tarea programada del USUARIO** (§1.4 del diseño: nunca un servicio del sistema que pida elevación). El comando exacto no lo dicta el código (cualquier mecanismo que lance `mirlum.exe watch` sirve); este es el patrón estándar sugerido:

```powershell
schtasks /Create /TN mirlum /TR "$env:LOCALAPPDATA\mirlum-bin\mirlum.exe watch" /SC ONLOGON /RL LIMITED
```

No uses `/RU SYSTEM` ni variantes que eleven privilegios. Alternativa GUI: Programador de tareas → "Crear tarea básica" → ejecutar **solo cuando el usuario esté conectado** → acción: `<ruta>\mirlum.exe watch`.

**Supervisión (Encargo 6):** `mirlum install` re-registra la tarea con el repaso de repetición (cada 1 min, indefinido) + `RestartOnFailure 3×1m` + sin tope de 72 h — si el daemon muere, el próximo repaso lo relanza (medido: `RestartOnFailure` NO reacciona a exit codes ≠ 0 del programa; el repaso sí). A mano: `mirlum service status` muestra si la tarea quedó con el repaso; consulta la definición con `schtasks /Query /TN mirlum /XML`.

### Linux

```sh
make build
mkdir -p ~/.local/bin && cp bin/mirlum ~/.local/bin/
```

Residente vía unidad `systemd --user` (patrón estándar sugerido; `~/.config/systemd/user/mirlum.service`):

```ini
[Unit]
Description=Observador local de agentes de IA (mirlum)

[Service]
ExecStart=%h/.local/bin/mirlum watch
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
```

```sh
systemctl --user enable --now mirlum
```

### macOS

```sh
make build
cp bin/mirlum ~/.local/bin/
```

Residente vía **LaunchAgent** (patrón estándar sugerido; `~/Library/LaunchAgents/com.mirlum.plist`):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.mirlum</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/TU_USUARIO/.local/bin/mirlum</string>
    <string>watch</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key><false/>
  </dict>
</dict>
</plist>
```

```sh
launchctl load ~/Library/LaunchAgents/com.mirlum.plist
```

## Uso

### Comandos (§7)

`mirlum install` / `mirlum uninstall` — ciclo de vida por USUARIO (ver [Instalar](#instalar) y [Desinstalar](#desinstalar)): binario + PATH de usuario + arranque automático **con supervisión** (reinicio automático si el daemon muere — Encargo 6) sin elevación, con datos conservados por defecto en el uninstall.

`mirlum service status` — consulta la SUPERVISIÓN del daemon (la instala `install`, la quita `uninstall` — este comando no duplica nada): si hay supervisión instalada y con reinicio automático (Windows: la tarea con repaso de repetición + RestartOnFailure; Linux: la unidad con `Restart=on-failure`; macOS: el plist con KeepAlive), si el daemon está vivo (sondeo del lock C2, el mismo que status/doctor) y, si cayó, desde cuándo (estimado por la ÚLTIMA ESCRITURA del buffer: el daemon es el único escritor — límite superior honesto de la caída). Tabla + `--json`.

`mirlum watch --once` — un único ciclo de descubrimiento + extracción y sale (ideal para probar sin dejar nada residente):

```powershell
mirlum watch --once
```

`mirlum watch` — daemon residente: toma el **lock a nivel de SO** sobre `<datadir>\daemon.lock` (PID dentro; `LockFileEx` en Windows, `flock` en POSIX; jamás bloquea el SQLite, C2), escribe las muestras en el buffer y loguea a `<datadir>\mirlum.log` (además de stderr). El buffer con muestras frescas ES el latido observable (O7); `status` sondea el lock y la frescura, jamás lo toma. Se detiene con Ctrl+C (cierra limpio y libera el lock).

`mirlum status` — resumen del host: sesiones RAÍZ activas en la ventana (`status.active_window`, default 24 h) con los hijos anidados debajo (`└─`) y sin inflar el conteo (X2), más estado re-evaluado en lectura (C1), modelo, tokens y costo de la ventana. **Ubicación y nombre legible (v1.6):** AGENTE muestra `<carpeta-del-proyecto> <id-corto-de-sesión>` (p. ej. `mi-proyecto b3f5F`) y la columna UBICACIÓN la ruta del directorio (con `~` para el home; `(desconocida)` si la fuente no la dio). La tabla es local: puede mostrar la ruta; el `--json` no la lleva salvo con `--with-paths` (compartible por defecto). **Nota (decisión del propietario 2026-12-06):** `display_name` (carpeta + id corto) SÍ viaja en el `--json` por defecto — útil para scripts; el basename puede codificar contexto sensible ('cliente-acme') y está documentado como sensible. **Encargo 6:** la cabecera dice cuánto lleva CAÍDO el daemon cuando no corre (estimado por la última escritura del buffer) y el estado de la supervisión (`supervisión: instalada (reinicio automático)` / `no instalada (corre mirlum install)`).

```powershell
mirlum status                     # tabla
mirlum status --json              # salida JSON (flag persistente en todos los comandos; sin rutas por defecto)
mirlum status --json --with-paths # el JSON incluye working_directory (opt-in, v1.6)
mirlum status --harness opencode --estado UNKNOWN   # filtros por harness y estado
mirlum status --agent 3f2a --window 2h --all        # substring de id, ventana, todas las sesiones
mirlum status --live              # vista en vivo (v1.6): refresco local cada 2s; Ctrl+C sale
mirlum status --live --interval 1s --estado WARNING # mínimo 500ms (valores menores se recalcan con aviso)
```

Toda salida `--json` (status, service status, doctor, install/uninstall, export y --live) incluye `contract_version` ("1.0"), independiente del `schema_version` del buffer: declara la versión del contrato de salida de la CLI, no la del almacenamiento (véase §7 de [`docs/DESIGN.md`](docs/DESIGN.md)).

**Vista en vivo (`--live`, v1.6):** refresca la MISMA vista de `status` cada `--interval` (default 2 s, mínimo 500 ms) leyendo el buffer en local — sin red, sin teclado (solo lectura + Ctrl+C). Cada ciclo abre, lee y CIERRA la conexión readonly del buffer: los checkpoints del WAL del daemon nunca quedan bloqueados. Con terminal usa la pantalla alterna y restaura la terminal al salir (Ctrl+C incluido) en Windows/macOS/Linux; sin terminal (pipe) o con `--json` emite UNA línea por CAMBIO (delta del contrato §1.5 y de la salud del daemon; JSONL con `--json`). En pantalla, las filas que cambiaron quedan resaltadas y debajo va el registro de eventos (máx 8, más reciente arriba: `hace 4 s: ses_db… pasó a WARNING`); la cabecera lleva la salud del daemon sondeada fresca por ciclo — si el daemon cae, el ciclo siguiente lo anuncia. Es lectora pura: sin buffer pide correr `mirlum watch` (nunca ejecuta el barrido frío).
Filtros: `--harness`, `--estado`, `--agent` (substring), `--window` (override de la config, p. ej. `2h`), `--all`. Sin buffer, `status` ejecuta un barrido frío en-proceso (no persiste nada; todos los estados salen `UNKNOWN daemon_not_running`, C1).

Exit codes estables (§7): `0` ok · `1` error · `2` uso incorrecto · `3` UNKNOWN persistente (algún agente mostrado, raíz o hija, quedó UNKNOWN; también el camino frío completo).

`mirlum doctor` — chequeos activos agrupados en: **rutas** (datadir/configdir/manifests.d por OS), **hash.key** (existencia, permisos, huella vs `meta.hash_key_id`, R8), **daemon** (lock/liveness C2, frescura C1), **manifiestos** (embebidos + overrides), **fuentes** (raíces y los tres archivos `.db`/`-wal`/`-shm` de las BD de harness, D2), **procesos** (corroboración A2), **rlimit** (solo POSIX), **buffer** (WAL, tamaño, retención, cursors) y **privacidad** con `--privacy`. Salida `--json` disponible. Exit 3 solo si hay chequeos ACTIVOS en FAIL.

```powershell
mirlum doctor
mirlum doctor --privacy     # allowlist vigente, campos hasheados, huella hash_key_id, muestra de attrs
```

`mirlum export` — volcado local del histórico (samples + rollup + agents, ya redactado y hasheado) a JSONL o CSV; escribe a stdout o a `--out` (sin red):

```powershell
mirlum export --json --since 24h --out historico.jsonl
mirlum export --csv --since 2026-12-01T00:00:00Z --out historico.csv
```

`--since`/`--until` aceptan duración (`24h`) o fecha RFC3339; `--out PATH` escribe a disco; `--harness` y `--agent` filtran. Sin buffer da un mensaje claro ("corre `mirlum watch` primero"): export NO escanea. **Rutas (v1.6):** por defecto el export no lleva rutas; `paths.path_policy` en `mirlum.toml` lo cambia — `hash` (default, como hoy) / `basename` (solo la carpeta) / `clear` (ruta completa; el comando imprime una advertencia de privacidad). La política nunca afecta a `status` local.

### Dónde vive todo

El **datadir** se resuelve por OS (§1.1) y se crea en la primera escritura:

| OS | Datadir | Config dir |
|---|---|---|
| Windows | `%LOCALAPPDATA%\mirlum` | `%USERPROFILE%\.config\mirlum` |
| Linux | `~/.local/share/mirlum` (respeta `XDG_DATA_HOME`) | `~/.config/mirlum` (respeta `XDG_CONFIG_HOME`) |
| macOS | `~/Library/Application Support/mirlum` | igual que Linux |

En el datadir (`internal/paths`):

- `buffer.db` (+ `-wal`/`-shm`) — buffer SQLite en WAL: la única interfaz entre daemon y CLI (D5). Desde la v1.10 lleva TAMBIÉN el estado de dedup entre ciclos (H1) **por filas** (tablas `dedup_sources`/`dedup_state`, internas — Encargo re-acotado 5).
- `hash.key` — ⚠️ **clave privada** de hash local (HMAC-SHA256 → `project_hash`), permisos solo-usuario (0600/DACL). La genera el primer arranque del daemon. **Jamás copiar, commitear ni compartir**: quien la tenga puede correlacionar los hashes de proyecto entre máquinas/copias.
- `mirlum.log` — log del daemon (nivel de `log.level` en config).
- `parser_state.json` — SOLO LEGADO (versiones anteriores a v1.10): el daemon lo migra a las filas del buffer en el primer arranque y lo retira; una instalación nueva nunca lo crea.
- `daemon.lock` — lock del daemon con PID (C2); el kernel lo libera al morir el proceso.

En el config dir: `mirlum.toml` (opcional; ver abajo) y `manifests.d/` (overrides de manifiestos en YAML, ADR-0007).

### Config (D8)

Opcional: si no hay archivo, se usan los defaults del diseño. Ruta default `~/.config/mirlum/mirlum.toml` (el binario también acepta `config.toml`; se puede apuntar a otra ruta con el flag persistente `--config`). Claves útiles (lista COMPLETA con defaults y comentarios en `internal/config/doc.go`):

```toml
[thresholds]
# stale_after = "15m"          # muestra más vieja que esto → UNKNOWN stale (C1)
# tokens_warn = 0              # WARNING por consumo en la ventana (0 = off)
# tokens_critical = 0          # CRITICAL por presupuesto agotado (0 = off)
# cost_warn_usd = 0.0          # WARNING por costo en la ventana (0 = off)
# cost_critical_usd = 0.0      # CRITICAL por presupuesto agotado (0 = off)
# Los motivos son budget_warning (WARNING) y budget_exhausted (CRITICAL);
# desactivados por defecto (0/ausente). Sin umbral no se emite estado de presupuesto.

[status]
# active_window = "24h"        # ventana de "agentes activos" en status (A3)

[watcher]
# hot_window = "15m"           # hot set del watcher (C3)

[resbudget]
# rss_max_mb = 50.0            # cap RESIDENTE del presupuesto (R9; no se relaja)
# rss_once_max_mb = 46.0       # cap PROPIO del one-shot en frío (medido + ~7 %)

[log]
# level = "info"               # debug|info|warn|error
```

Un archivo presente con claves desconocidas o valores inválidos es **error claro**: nunca defaults silenciosos (D8).

### Qué NO hace

- **Sin red**: ningún comando escucha en ningún puerto (ni siquiera loopback) ni hace llamadas salientes; el único canal con el daemon es el buffer en disco (D5).
- **Sin comandos al harness**: no ejecuta nada en `claude-code`/`opencode`/`hermes`; solo lee archivos en disco (BD SQLite en modo `ro`, JSONL, JSON) sin escribir jamás en el árbol del harness.
- Los datos son métricas-only: rutas y slugs de proyecto van hasheados con `hash.key`; el contenido de transcripciones se descarta en la etapa `redact` (§6.2).
- Un **UNKNOWN con motivo** no es un fallo del binario: significa que no se puede afirmar el estado con confianza (`daemon_not_running`, `stale`, `schema_unverified`, `schema_drift`, `source_unreadable`) — el motivo dice exactamente qué falta.
- Estado honesto del hito 1: `hermes` está pendiente (se construye en el hito 2) y el parser de `claude-code` está verificado con captura real 2.1.347 (mock Anthropic, 2026-12-15); `subagents/`/`tool_result`/`resume` siguen documentales.

## Desinstalar

**Vía recomendada: `mirlum uninstall`** — revierte en orden lo que `install` hizo (idempotente: sin instalación previa → mensaje claro, exit 0):

```powershell
mirlum uninstall
```

1. **Detiene el daemon residente** si corre: sondea el lock `daemon.lock` SIN tomarlo (C2), valida que el poseedor ES un proceso de Mirlum (nombre/exe) antes de señalizar — jamás mata un PID arbitrario — y lo detiene con shutdown elegante (señal/`taskkill`; fuerza solo si el lock no se libera, verificada por sondeo).
2. **Quita el arranque automático del usuario**: `schtasks /Delete /TN mirlum /F` (Windows) / `systemctl --user disable --now mirlum` + borra la unidad (Linux) / `launchctl unload` + borra el plist (macOS).
3. **Quita del PATH del usuario SOLO la carpeta del binario** (el resto del PATH y de los rcs queda intacto).
4. **Borra el binario copiado** (`%LOCALAPPDATA%\mirlum-bin\`, `~/.local/bin/mirlum`) y su carpeta si quedó vacía.
5. **Datos: por defecto CONSERVA** datadir+config (y `hash.key`) e imprime las rutas que quedan.

Con `--purge-data` borra además datadir+config: imprime ANTES la **advertencia R8** ("borrar hash.key rompe la correlación de `project_hash` de forma irreversible") y una advertencia separada si `hash.key` existe, y exige confirmación interactiva (`y`) o `--yes` para scripts.

```powershell
mirlum uninstall --purge-data          # interactivo (pide 'y')
mirlum uninstall --purge-data --yes    # scripts (sin prompt)
```

Si solo quieres reiniciar las métricas conservando la correlación, borra `buffer.db*` (el estado de dedup vive dentro del buffer desde v1.10) — y, si tu instalación es anterior, también `parser_state.json` — pero **CONSERVA `hash.key`** (ver abajo).

### Desinstalación manual (alternativa documentada)

En orden (desinstalar es borrar: no hay registro de Windows, paquetes ni entradas de sistema que limpiar):

1. **Parar el daemon residente**: Ctrl+C en la consola si corre manual, o desactivar el arranque automático (paso 2) y matar el proceso si sigue vivo. El lock `daemon.lock` se libera al morir el proceso (kernel, C2) — no hace falta borrar el archivo a mano.
2. **Quitar el arranque automático**:
   - Windows: `schtasks /Delete /TN mirlum /F` (o borrar la tarea en el Programador de tareas).
   - Linux: `systemctl --user disable --now mirlum` y borrar `~/.config/systemd/user/mirlum.service`.
   - macOS: `launchctl unload ~/Library/LaunchAgents/com.mirlum.plist` y borrar el `.plist`.
3. **Quitar el binario**: borrarlo de la carpeta donde lo copiaste (`%LOCALAPPDATA%\mirlum-bin\`, `~/.local/bin/`) y, si añadiste la carpeta al PATH, quitarla ahí (o simplemente dejar de referenciarla).
4. **Borrar datos** (si no vas a volver a usar Mirlum):
   - Datadir completo: `%LOCALAPPDATA%\mirlum` / `~/.local/share/mirlum` / `~/Library/Application Support/mirlum`.
   - Config dir: `~/.config/mirlum` (incluye `manifests.d/`).

**Advertencia de privacidad al borrar `hash.key`**: si se borra, los `project_hash` ya persistidos DEJAN de correlacionar con los hashes que genere una clave futura (irreversible por diseño, R8). Si solo quieres reiniciar las métricas conservando la correlación, borra `buffer.db` + `buffer.db-wal` + `buffer.db-shm` (el estado de dedup vive dentro del buffer desde v1.10; en instalaciones anteriores también `parser_state.json`) pero **CONSERVA `hash.key`**.

**Re-escaneo limpio** (sin desinstalar): borrar solo el buffer regenera las métricas en el próximo `watch --once`. Útil si el buffer se creó con una versión con bugs — por ejemplo, el defecto del rekey del estado de dedup corregido en v1.5 (los acumulados de sesión se perdían entre ciclos): en ese caso borra `buffer.db*` (y `parser_state.json` en instalaciones anteriores a v1.10), conserva `hash.key`, y corre `mirlum watch --once` de nuevo.

## Documentación

- [`docs/DESIGN.md`](docs/DESIGN.md) — diseño técnico v1.12 del hito 1 (arquitectura, esquema SQLite, manifiestos, tests, plan de construcción, criterio de éxito §13).

## Criterio de éxito (§13, medido)

> "Mirlum status muestra agentes reales de los harnesses seleccionados en menos de un segundo, dentro del presupuesto de recursos, en las tres plataformas windows, mac y linux."

Dos caminos (A4): **caliente** (criterio de éxito, < 1 s leyendo el buffer con daemon vivo) y **frío** (objetivo < 30 s con barrido one-shot sobre hasta 1000 sesiones). Los tests `TestCriterio13CaminoCaliente`/`TestCriterio13CaminoFrio` (`internal/cli`) miden `status` end-to-end con 1000 sesiones-raíz + hijos; `TestResourceBudget` (`internal/resbudget`) mide el presupuesto de recursos sobre el binario REAL como subproceso, con aserción DUAL (margen relativo contra línea base del mismo runner + capes absolutos configurables en config/env, R9). `make test-budget` / `make criterio13`.

Estas mediciones se ejecutan **aisladas**: `go test -p 1` (los paquetes no compiten entre sí) y, en CI, en pasos propios separados de la suite de corrección. Motivo medido (windows/amd64, 14/12/2026): el camino frío tarda **11,7 s aislado** y **29,3–34,7 s con la suite en paralelo**; aunque no alcanza el cap de 30 s, el límite relativo sí se contamina. Un test de tiempo que compite con otros paquetes mide la carga de la máquina, no el producto.

### Números medidos — Windows (host de desarrollo, 5/12/2026)

| Medición | Valor | Referencia |
|---|---|---|
| §13 camino caliente | **43 ms** (1000 raíces + 2000 hijos anidados, 9000 muestras; mejor de 3) | < 1 s ✓ |
| §13 camino frío | **11.8 s** (1000 sesiones × 100 líneas JSONL, sin buffer) | objetivo < 30 s ✓ |
| resbudget bases del runner | minimal 12 MB · media-escala 18-24 MB · árbol vacío (ref. §9.4) 12 MB | — |
| resbudget A: one-shot (100 sesiones × 200 líneas) | RSS pico 22.7 MB (8/12/2026; datadir limpio) | cap one-shot 46 MB ✓ |
| resbudget A a escala COMPLETA §9.4 (1000 sesiones, 594 MB; 8/12/2026) | RSS pico **42.6–43.1 MB** → cap propio 46 MB (`rss_once_max_mb`; 3 corridas) | ✓ |
| resbudget escalado 1/10 → 1/5 (8/12/2026; datadir limpio por corrida) | 22.7 → 29.1–30.0 MB (delta +6.3–7.6 MB al duplicar el árbol) | margen 10 MB ✓ |
| resbudget C: reposo 15 s | CPU 0.10-0.21 % de un núcleo; RSS estable (delta ≈ 0) | cap 1 % ✓ |
| resbudget B: tormenta 15 s (debounce P4 activo) | CPU 0.10-0.61 %; RSS 31.4–32.2 MB a escala completa (8/12/2026) | cap 2 % ✓ |
| resbudget D: corrida con ciclos | RSS mínima de las ventanas 2..N en 38.9–42.0 MB (extremos de 3 corridas a escala completa; delta por corrida 1.1–3.1 MB; primera ventana descartada; 8/12/2026) | delta < 5 MB ✓ |

CI re-mide TODO esto por plataforma (windows/macos/ubuntu, pasos con `-v`); los números de CI quedan en el log del job `test` y la línea base del runner se registra en cada corrida (R9).

### Hallazgo del presupuesto a la escala completa del generador §9.4 (RESUELTO, v1.5)

A la escala COMPLETA del generador de §9.4 (50 proyectos × 20 sesiones × 2000 líneas ≈ 594 MB JSONL, 1000 sesiones), el presupuesto **RSS pico < 50 MB NO se sostenía** (medido en Windows, 2b1aada): pico del one-shot ≈ **775 MB**, residente estable ≈ **89 MB**. Diagnóstico (heap profile + gctrace): NO era fuga (heap live plano durante los ciclos) — eran TRES costes de escalado del **estado de dedup H1**, todos corregidos (v1.5, decisión del propietario: optimizar el estado):

1. **`DedupStateStore.Save` en streaming** — el `marshalIndent` anterior serializaba TODO el árbol en memoria (~517 MB asignados por Save a escala). Ahora escribe las fuentes una a una sobre un writer buffered: **211 ms y 36 MB asignados por Save** a la misma escala (benchmark `BenchmarkDedupSaveEscala94`), formato versionado v2 sin perder compatibilidad de lectura.
2. **Buckets de mapa Go que no encogen** — la consolidación FIFO (delete) NO devuelve la memoria de los buckets: 1000 fuentes con buckets de 1000 entradas retenían ~100 MB para 257 entradas vivas cada una (factor dominante del residente). Tras cada consolidación el mapa se RECONSTRUYE (`rebuildUsage`).
3. **Cap GLOBAL a escala Store** — el cap por fuente (512) deja el total creciendo linealmente con el nº de fuentes: `aggregate.dedup_state_total_cap` (default 32768) consolida bajo presión las fuentes MENOS recientemente activas hasta su ventana caliente; los totales siguen EXACTOS (viven en `__consolidated__` y, para las deltas, en la última muestra persistida, §6.1/C5).

Desde la **v1.10** (Encargo re-acotado 5) el estado de dedup vive además **POR FILAS dentro del buffer SQLite** (`dedup_sources`/`dedup_state`, internas) y ya no como documento JSON: la escritura es incremental (dif por fuente, jamás materializa el árbol), la carga es por demanda (O(estado activo), no O(histórico)) y el arranque ya no deserializa el documento completo. La política de arriba NO cambia — solo el almacén. `parser_state.json` se migra al primer arranque del daemon y se retira.

Además se corrigió un **defecto del paso 4** detectado en la auditoría: `Ingest` persistía el estado bajo la clave rel del parser y `State()` lo buscaba con la clave fuente-segura del cursor — el estado NUNCA se reencontraba entre pasadas y los acumulados de sesión se perdían en cada ciclo. Ahora el estado viaja con su cursor (rekey en el wiring; formato v2; el v1 legado se descarta al cargar).

Números ANTES → DESPUÉS a la escala completa §9.4 (Windows, mismo runner, `MIRLUM_RESBUDGET_SCALE=1/1`):

| Métrica (§9.4 completo, 1000 sesiones) | ANTES (2b1aada) | DESPUÉS (v1.5) |
|---|---|---|
| A: one-shot, RSS pico | 775.2 MB | **40.1 MB** |
| A: one-shot, duración/corrida | 16.5 s | 15.4 s |
| C: reposo, RSS estable | 88.0→88.6 MB | 34.5→33.0 MB |
| B: tormenta, RSS pico | 88.6 MB | **35.7 MB** |
| D: 2 ciclos, RSS mínima por ciclo | 38.1→40.3 MB | 29.7→30.1 MB (delta 0.45 MB) |
| RSS pico global | 775.2 MB | **40.1 MB** (cap 50 MB ✓, margen relativo ×1.25 ✓) |
| `DedupStateStore.Save` (1000 fuentes × 257k entradas) | 777.7 ms · 516.9 MB asignados | 211.4 ms · 36.4 MB asignados |

El escalado quedó acotado/sublineal: al duplicar el árbol 1/10 → 1/5 el pico crece en el rango medido (22.7 → 29.1–30.0 MB) y el coste restante es el escaneo, no el estado. La CI ejecuta el presupuesto a la ESCALA COMPLETA (`MIRLUM_RESBUDGET_SCALE=1/1` en ci.yml), con la aserción DUAL intacta (R9): margen relativo ×1.25 contra la base media-escala del mismo runner + capes absolutos. Desde la v1.10 hay DOS capes de RSS (T4): el residente de 50 MB (`rss_max_mb`, intacto, para reposo/tormenta/ciclos y el pico global) y el propio del one-shot en frío, **46 MB** (`rss_once_max_mb`, re-medido 42.6–43.1 MB a escala completa el 8/12/2026); además `TestEscaladoPicoAcotado` verifica en CI que el pico 1/10 → 1/5 crece de forma acotada (22.7 → 29.1–30.0 MB con datadir limpio, margen 10 MB).

## Notas del scaffold

- **Módulo:** el path del módulo Go es `github.com/duvango/mirlum` (ver `go.mod`); los imports de `internal/...` lo usan.
- Los stubs de `internal/` están marcados con `// TODO(M1.x): ...` referenciando el paso del plan de construcción (§12) que los implementa.
- Los manifiestos embebidos en `internal/harness/manifest/manifests/` son **REAL v1.5** para `claude-code` y `opencode` (según §3.3 y §2.2); `hermes` sigue siendo placeholder `[A VERIFICAR]` (se construye en pasos 7+ del §12). Los fixtures de `claude-code` son documentales, marcados `schema_unverified` hasta captura real en un host con instalación.
- `testdata/fixtures/claude-code/` — **fixturados (paso 7, M1.5)**: documentales hasta captura real (`schema_unverified`); el README de la carpeta detalla procedencia y casos.
