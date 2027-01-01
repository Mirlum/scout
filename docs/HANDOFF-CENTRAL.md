# Scout — estado actual y handoff para el equipo de la central

| | |
|---|---|
| **Corte** | 2026-12-31 |
| **Binario** | Scout v1.20 (`scout version`) |
| **Esquema del buffer** | `schema_version` 1.8, `identity_version` 1 |
| **Contrato `--json`** | `contract_version` 1.0 |
| **Alcance de este documento** | **Solo funcionalidad implementada y verificada en el repositorio.** Lo que la central debe construir se lista aparte en la §12. |

---

## 0. Resumen ejecutivo

Scout es hoy un **observador local, de solo lectura, para un usuario**, con:

- **Un daemon por usuario** (`scout watch`) que vigila en disco las sesiones de los harnesses de IA y las convierte en **muestras de métricas** dentro de un buffer SQLite local (`buffer.db`, WAL).
- **Una CLI** (`scout`) con: instalación por usuario, `status` (tabla / `--live` / `--json`), `doctor`, `export` (JSONL/CSV), `definitions` y `sources` (descubrimiento de definiciones de agentes/skills), y `service status`.
- **Cuatro harnesses implementados**: OpenCode, Claude Code, Antigravity y Codex. **Hermes no está implementado** (manifiesto placeholder, diferido).
- **Cero red**: no abre puertos, no escucha en loopback, no llama a ningún servicio; todo se lee y escribe en disco local. No existe todavía la central, ni un cliente de push, ni una UI web (§12).

El daemon ya deja preparadas las piezas para una futura central: `host_id` estable en `meta`, `sync_outbox` lleno con payloads ya redactados (sin envío), `schema_version`, `contract_version`, `export` y tablas LOCAL-ONLY separadas del contrato de sincronización.

---

## 1. Flujo de punta a punta (de instalar a consultar)

1. El usuario ejecuta **`scout install`** desde una terminal (Scout es un binario CLI; no hay instalador gráfico). Se copia a una carpeta de usuario, se añade al PATH y se crea el arranque automático con supervisión.
2. Al arrancar el daemon (**`scout watch`** o el arranque automático), si no hay configuración se usan los valores por defecto de `internal/config`; si se crea `scout.toml`/`config.toml` en `~/.config/scout`, se valida de forma estricta.
3. El daemon detecta qué harnesses tienen **datos presentes en disco** según los manifiestos embebidos (o overrides en `~/.config/scout/manifests.d/*.yaml`), construye un pipeline por harness y crea/abre `buffer.db` (lo migra al esquema actual si hace falta).
4. El daemon recorre las fuentes de cada harness (SQLite en solo lectura, JSONL, etc.), extrae **solo métricas y metadatos allowlisted**, los pasa por el redactor y calcula el estado de cada sesión/agente. Todo se persiste en **una transacción por ciclo**.
5. El daemon atiende eventos del sistema de archivos (con debounce) y una reconciliación periódica; en cada ciclo también agrega deltas/rollup, llena `sync_outbox`, registra la forma observada (`schema_observations`) y, en la reconciliación, escanea las **definiciones** declaradas en `sources.toml`.
6. El usuario consulta:
   - **`scout status`** (tabla local / `--live` / `--json`), que lee el buffer en solo lectura y reevalúa frescura y estado del daemon en el momento de la lectura;
   - **`scout doctor`** (diagnóstico) y **`scout doctor --privacy`**;
   - **`scout export`** (volcado local JSONL/CSV);
   - **`scout definitions`** / **`scout sources`** (definiciones de agentes/skills y perímetro de búsqueda).
7. **`scout uninstall`** detiene el daemon, quita el arranque automático/PATH/binario y conserva los datos por defecto.

---

## 2. Instalación y desinstalación

Scout no tiene asistente gráfico ni “doble click”: el instalador es el **propio binario** ejecutado por terminal (`scout install`).

### `scout install`

- **Todo por usuario, sin elevación**: nunca pide administrador ni instala un servicio del sistema.
- Copia el binario en ejecución a:
  - Windows: `%LOCALAPPDATA%\scout-bin\scout.exe`
  - Linux/macOS: `~/.local/bin/scout`
- Añade esa carpeta al **PATH del usuario** (sin duplicar si ya está).
- Crea el **arranque automático con supervisión** (si el daemon muere, se relanza):
  - Windows: tarea programada `ONLOGON` en modo limitado (sin `/RU SYSTEM`), con reintentos de reinicio (3 × 1 min en fallo).
  - Linux: unidad `systemd --user` (`~/.config/systemd/user/scout.service`) con `Restart=on-failure` + `RestartSec`.
  - macOS: `LaunchAgent` (`~/Library/LaunchAgents/com.scout.plist`) con `KeepAlive`.
- Flags: `--no-task` (solo binario + PATH, sin arranque automático) y `--run-now` (lanza un primer `watch` en segundo plano).
- Es **idempotente**: volver a ejecutarlo actualiza el binario si es más nuevo.
- `scout service status` consulta (sin duplicar lógica) si hay supervisión instalada, si el daemon está vivo y, si está caído, desde cuándo (estimado por la última escritura del buffer).

### `scout uninstall`

- Detiene el daemon si corre (**solo si el proceso del lock es realmente Scout**; nunca mata un PID ajeno).
- Quita el arranque automático, la entrada del PATH (solo la carpeta del binario) y el binario copiado.
- En Windows, si el `uninstall` corre desde el propio binario instalado, lo aparta a `<binario>.old` y el residuo se limpia en el siguiente `install`/`uninstall`.
- **Conserva datos y configuración por defecto** (`buffer.db`, `hash.key`, `sources.toml`…) e imprime su ruta.
- Con `--purge-data` (y confirmación interactiva o `--yes`) elimina datadir + configdir; avisa antes de que borrar `hash.key` rompe de forma irreversible la correlación de `project_hash` (R8).

---

## 3. Dónde vive todo

| Elemento | Ruta |
|---|---|
| **Datadir** | Windows `%LOCALAPPDATA%\scout` · Linux `$XDG_DATA_HOME/scout` o `~/.local/share/scout` · macOS `$XDG_DATA_HOME/scout` o `~/Library/Application Support/scout` |
| Buffer SQLite | `<datadir>/buffer.db` (+ `-wal`/`-shm`) |
| Clave local de hash | `<datadir>/hash.key` (32 bytes, permisos de usuario; nunca viaja) |
| Lock del daemon | `<datadir>/daemon.lock` (NO es lock SQLite) |
| Log del daemon | `<datadir>/scout.log` |
| Configuración | `~/.config/scout/scout.toml` (o `config.toml`; respeta `XDG_CONFIG_HOME`) |
| Overrides de manifiestos | `~/.config/scout/manifests.d/*.yaml` (reemplaza el manifiesto embebido del mismo harness) |
| Perímetro de definiciones | `~/.config/scout/sources.toml` |

El datadir se crea con permisos de usuario (0700 en POSIX). La CLI abre el buffer en **solo lectura** (`mode=ro`, `busy_timeout`); solo el daemon (o `watch --once`, o la migración al abrir en modo escritor) escribe.

---

## 4. Configuración (`scout.toml` / `config.toml`)

- Un archivo ausente = valores por defecto del diseño. Un archivo presente con **claves desconocidas o valores inválidos** produce error claro (no hay fallback silencioso).
- Valores por defecto actuales:

| Sección | Clave | Default |
|---|---|---|
| `thresholds` | `active_after` | `90s` |
| | `stale_after` | `15m` |
| | `tokens_warn` / `tokens_critical` | `0` / `0` (desactivados) |
| | `cost_warn_usd` / `cost_critical_usd` | `0` / `0` (desactivados) |
| `status` | `active_window` | `24h` |
| | `cold_scan_timeout` | `25s` |
| | `colors` | `auto` |
| | `show_all` | `false` |
| `watcher` | `hot_window` | `15m` |
| | `reconcile_interval` | `60s` |
| | `reconcile_enabled` | `true` |
| | `debounce` | `500ms` |
| `process` | `interval` | `15s` |
| `retention` | `raw_days` | `7` |
| | `rollup_days` | `365` |
| | `outbox_days` | `30` |
| | `agent_idle_days` | `90` |
| | `max_raw_rows` | `200000` |
| | `disk_cap_mb` | `200` |
| | `compact_interval` | `24h` |
| `aggregate` | `dedup_state_cap` / `dedup_state_total_cap` | `512` / `32768` |
| `resbudget` | `rss_max_mb` / `rss_once_max_mb` | `50` / `46` |
| | `cpu_idle_percent` / `cpu_storm_percent` | `1.0` / `3.0` |
| `paths` | `path_policy` | `hash` (`hash` \| `basename` \| `clear`) |
| `log` | `level` | `info` |

`paths.path_policy` governa **solo** la salida compartida (`export` hoy y el push futuro); nunca afecta a `status` local ni a `agent_locations`.

---

## 5. El daemon (`scout watch`) y `scout watch --once`

- **Un daemon por usuario**: toma un lock exclusivo sobre `<datadir>/daemon.lock` (flock en POSIX / LockFileEx en Windows; nunca bloquea SQLite) y escribe en el archivo `PID <pid> <fecha> ct=<create_time_ms>`. Si otro proceso ya lo posee, falla con error claro. La CLI (`status`/`doctor`) **sondea** el lock sin tomarlo y valida que el PID sea realmente Scout (nombre/ejecutable y `create_time`, con tolerancia de ±2 s por redondeo en Linux).
- `watch --once`: ejecuta **un único ciclo** de descubrimiento+extracción+persistencia y sale. `watch`: queda residente.
- **Qué hace en cada arranque**: crea/abre el buffer, aplica migraciones, escribe `meta.host_id` si falta (hostname del SO; estable por instalación), registra `hash_key_id`, carga manifiestos embebidos + overrides, resuelve las rutas por OS y construye un pipeline por harness **con datos presentes** (si no hay datos, ese harness no se instancia).
- **Disparadores de escaneo**:
  - **Eventos de sistema de archivos** (fsnotify por directorios; hot set de 15 min) con **debounce de 500 ms** por target: una ráfaga de escrituras produce un solo escaneo al pausar.
  - **Reconciliación lenta cada 60 s** (configurable/desactivable) que cubre directorios fríos y promueve/degrada el hot set.
  - Al arrancar hace un ciclo completo.
- **Persistencia**: cada ciclo escribe en **una transacción SQLite** (`PersistCycle`): agents, samples, delta/rollup, cursors, `sync_outbox`, `schema_observations`, `agent_locations`; en la reconciliación además ejecuta el escaneo de definiciones y persiste sus ocurrencias (nunca por evento).
- **Estado en disco**: el estado que se guarda en `samples` es el derivado por el parser en ese ciclo; al leer, `status` **reevalúa en el momento** la frescura y la vida del daemon (ver §7): si el daemon está caído o la muestra caducó, muestra `UNKNOWN` con motivo `daemon_not_running` o `stale`, degradando estados persistidos válidos.
- **Compaction/retención**: tarea periódica (`compact_interval` 24 h o al superar `max_raw_rows`): agrega el crudo a `samples_rollup` (buckets horarios) antes de podar `samples` a 7 días, poda rollups a 365 días, `agent_locations`/agents inactivos a 90 días, `sync_outbox` no enviado a 30 días, y aplica el tope de disco (`disk_cap_mb`).
- **Supervisión/errores**: si el daemon muere abruptamente, la supervisión de `install` lo relanza; un pánico no recuperado se registra redactado en el log y termina con exit 70.
- **Privacidad en el daemon**: la clave `hash.key` se genera/lee en el datadir; nunca se registra ni se envía.

---

## 6. Harnesses implementados

| Harness | Estrategia | Fuente que lee | Estado de coste | Notas |
|---|---|---|---|---|
| **opencode** | `sqlite_table_scan` | `~/.local/share/opencode/opencode.db` (SQLite `mode=ro`, WAL; `session_v2`, `session_message`, `session_part`, `project`) | `cost_source: session_column` (`session_v2.cost`) | Verificado con datos reales del host. |
| **claude-code** | `jsonl_line_schema` | `~/.claude/projects/<slug>/<uuid>.jsonl` + `<uuid>/subagents/agent-<agentId>.jsonl` | `cost_source: none` | Captura real 2.1.347 (mock Anthropic, 2026-12-15); subagents/tool_result/resume documentales. |
| **antigravity** | `jsonl_brain` | `~/.gemini/antigravity` y `~/.gemini/antigravity-ide`: `brain/<uuid>/.system_generated/logs/transcript.jsonl` + metadatos laterales | `cost_source: none` | Título/espacio desde `agyhub_summaries_proto.pb`; modelo desde `conversations/<uuid>.db`; `.pb` opaco → modelo UNKNOWN. |
| **codex** | `jsonl_rollout` | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` y `~/.codex/archived_sessions/` + `state_5.sqlite` (título) | `cost_source: none` | Captura 0.180.0; `.jsonl.zst` (rollouts comprimidos) se omite honestamente. |
| **hermes** | — | — | — | **NO implementado**: manifiesto placeholder diferido; `doctor` lo marca como pendiente. |

### 6.1 OpenCode
- Descubre sesiones en `session_v2` (la tabla v2; las tablas v1 congeladas `session`/`message`/`part` están prohibidas por C4).
- Extrae por sesión: `id`, `parent_id`, `directory` (ruta LOCAL-ONLY), `agent`, `model` (JSON `{id, providerID, variant}` con extracción quirúrgica), `cost`, tokens (`input`/`output`/`reasoning`/`cache_read`/`cache_write`), `version`, tiempos, `idle_outcome`, y actividad de `session_part`/`session_message` (contadores; nunca contenido).
- El token/coste agregado se lee de las columnas de `session_v2` (`tokens_source: session_v2_columns`); la serie temporal de mensajes no es fuente de agregados.
- Cursores por tabla (`rowid`/`orderBy`); dedup H1 por `message.id` (último valor gana) en estado por filas (`dedup_sources`/`dedup_state`).
- Subagentes: `session_v2.parent_id` → `agents.parent_agent_id`; el estado se deriva del propio dato de la sesión (ver §7).
- Manifiesto: `internal/harness/manifest/manifests/opencode.yaml`.

### 6.2 Claude Code
- `jsonl_line_schema`: lee los `.jsonl` de proyectos con **streaming por offset** (cursor por archivo), tolerando BOM/CRLF/línea truncada/líneas no-JSON; deduplica `usage` de un mismo turno por `message.id` (último gana) y tolera tipos bookkeeping conocidos.
- Extrae tokens (input/output/cache_read/cache_creation), modelo, timestamps, `sessionId`, `uuid`, `isSidechain`, `agentId` (subagentes); el `cwd` se **hashea** con la clave local para `project_hash` (nunca se guarda en claro en samples).
- Subagentes: archivos `subagents/agent-<agentId>.jsonl` enlazados por `toolUseResult.agentId`; el id nativo es `<session-uuid>/<agentId>`.
- `cost_source: none`: el transcript tiene líneas `cost-state` con coste real pero **no está implementado** extraerlas; no se muestra coste.

### 6.3 Antigravity
- `jsonl_brain`: un directorio `brain/<uuid>/` por sesión; lee completo `.system_generated/logs/transcript.jsonl` en cada ciclo (sin cursor/dedup). Tokens por paso sumados (`input_tokens`/`output_tokens`/`cache_read_tokens`); `turns` = líneas `source=MODEL`; `tool_calls` contados.
- Título y `cwd` desde `agyhub_summaries_proto.pb` (LOCAL-ONLY, redactados); modelo desde `conversations/<uuid>.db` (`gen_metadata`); si solo hay `.pb` opaco → modelo vacío/UNKNOWN.
- Subagentes: `.system_generated/subagents/<hijo>.json` del padre (`conversationId` = uuid del hijo en la misma raíz) → `parent_agent_id`; `subagentDescriptor.role` (fallback `typeName`) como nombre LOCAL-ONLY del hijo.
- Estado de turno: último paso `MODEL PLANNER_RESPONSE DONE` sin `tool_calls` → `turno_succeeded`; si no, recencia (`actividad_reciente`/`historica`).
- Hash de forma certificado (`KnownSchemaHashes`) para las dos raíces.

### 6.4 Codex
- `jsonl_rollout`: recorre `sessions/YYYY/MM/DD/rollout-*.jsonl` (un fichero por hilo) y `archived_sessions/`; full-read por ciclo, sin cursor/dedup. Los `.jsonl.zst` comprimidos se omiten.
- Envelope `{timestamp, ordinal?, type, payload}`. Extrae: `session_meta` (id/session_id, cwd, source, parent/subagent), `turn_context.model`, `token_usage_record.thread_token_usage` (tokens acumulados; fallback `token_count.info.total_token_usage`), `turns` (nº de `task_complete`), `tool_calls` (contados por tipo de `response_item`, sin argumentos).
- Estado de turno: `task_complete` sin `error` → `turno_succeeded`; con `error` reciente → CRITICAL `agent_turn_failed` (antiguo → `historica`); turno abierto reciente → `turno_en_curso`, rancio → WARNING `running_sin_avance`; sin eventos → recencia.
- Subagentes: `session_meta.parent_thread_id` (+ `agent_role`/`agent_nickname` o `source.subagent.thread_spawn`) resuelto solo si el padre existe en la misma raíz; nombre LOCAL-ONLY en `agent_locations.subagent`.
- Título LOCAL-ONLY desde `state_5.sqlite` tabla `threads` (leída `mode=ro`); `rollout_path` sirve para elegir el rollout vigente si hay duplicados del mismo hilo.
- Hash de forma certificado: `ed3ed915…` (captura 0.180.0).

### 6.5 Hermes
- Existe un manifiesto placeholder (`hermes.yaml`) y aparece en la lista de procesos que `doctor` consulta, pero **no está implementado** como fuente de sesiones; se difiere a un hito posterior.

### 6.6 Certificación de forma y drift
- Cada parser calcula un **hash de forma** (SHA-256 de las claves/tipos observados, sin valores). Los hashes verificados contra fixtures reales viven en `daemon.KnownSchemaHashes`.
- Cada paso con forma observada se registra en `schema_observations`; `doctor` lo reporta como información de auditoría (“schema verified…” o “format not certified…”). Desde v1.17 un hash no certificado **no** fuerza UNKNOWN: el estado se deriva mecánicamente; el UNKNOWN queda para `schema_drift`, `source_unreadable`, `daemon_not_running` y `stale`. Un ratio de líneas desconocidas por encima del umbral produce `UNKNOWN/schema_drift`.

---

## 7. Estado, muestra y contrato de datos

### 7.1 Estados y motivos
- **Estados del contrato**: `OK`, `WARNING`, `CRITICAL`, `UNKNOWN`. Un estado **siempre** lleva `reason` no vacío; `confidence` es `measured` o `estimated`.
- **Reevaluación al leer** (`status`): si el último sample es más viejo que `stale_after` o el lock dice que el daemon no está vivo, el estado mostrado es `UNKNOWN` con motivo `stale` / `daemon_not_running` (y la tabla muestra el último estado conocido atenuado, p. ej. `UNKNOWN (OK 20.0h ago)`). Si hay un motivo UNKNOWN específico persistido, se conserva como razón secundaria.
- **Estados por harness**:
  - OpenCode: `turno_en_curso`, `running_sin_avance` (WARNING), `agent_turn_failed` (CRITICAL por `idle_outcome=failed` reciente), `actividad_reciente`, `turno_succeeded`, `historica`.
  - Claude Code: `actividad_reciente` / `historica` según recencia.
  - Antigravity y Codex: los estados de turno descritos en §6 (incluye `turno_succeeded`, `agent_turn_failed`, `turno_en_curso`, `running_sin_avance`, `actividad_reciente`, `historica`).
- **Umbrales de consumo** (`thresholds.tokens_warn`, `tokens_critical`, `cost_warn_usd`, `cost_critical_usd`): configurables, desactivados por defecto; cuando se activan evalúan la ventana de `status.active_window` y producen `budget_warning` / `budget_exhausted`.
- **Nesting**: un hijo con `parent_agent_id` verificado se anida bajo su padre; si el padre no está en el inventario el hijo se muestra como raíz. El resumen cuenta **sesiones raíz** (`agents (root)`) y muestra `(+N nested children)`; el consumo de tokens suma raíces + hijos visibles.

### 7.2 Muestra persistida (`samples`)
Columnas: `id` (autoincremental; `sync_seq`), `agent_id`, `ts`, `model`, `tokens` (in+out del periodo), `estado`, `confidence`, `attrs` (JSON métricas-only, ≤ 8 KB).
`attrs` contiene solo claves permitidas: p. ej. `status_reason`, `tokens_input`/`tokens_output`/`tokens_reasoning`/`tokens_cache_read`, `tool_calls`, `turns`, `session_id`, `parent_agent_id`, `last_timestamp`, y `cost_usd` solo donde la fuente lo aporte. **Nunca** contenido, prompts, tool args ni rutas en claro.

### 7.3 Coste
- **Solo OpenCode** tiene `cost_source: session_column`: lee `session_v2.cost` (REAL) y lo propaga como `cost_usd`; `0.0` es dato válido y medido (`has_cost=true`), por eso la tabla puede mostrar `$0.0000`. En el host actual **todas** las sesiones tienen `cost=0` en la BD de OpenCode (también `session_message.data.cost` = 0), así que Scout no tiene un coste distinto de cero.
- **Antigravity, Claude Code y Codex** tienen `cost_source: none`: no hay coste en las fuentes legibles que Scout consume → la columna COST muestra `-` y el resumen no imprime “window cost”. No hay coste estimado implementado.
- La BD de OpenCode cachea precios por modelo en `~/.cache/opencode/models.json`; Scout **no** los consume.

---

## 8. Comandos de la CLI (implementados)

| Comando | Qué hace / cómo |
|---|---|
| `scout install [--no-task] [--run-now]` | Instalación por usuario: copia binario, PATH y arranque con supervisión (§2). |
| `scout uninstall [--purge-data] [--yes]` | Desinstalación segura; conserva datos por defecto (§2). |
| `scout watch [--once]` | Daemon residente o un único ciclo (§5). |
| `scout status [flags]` | Tabla de estado local desde el buffer en solo lectura. Flags: `--harness`, `--estado`, `--agent` (substring), `--all`, `--window` (p. ej. `2h`), `--json`, `--with-paths`, `--live`, `--interval` (mín. 500ms). |
| `scout status --json` | Contrato JSON con `contract_version` (1.0), `generated_at_ms`, `window_ms`, `last_sample_ms`, `daemon` (running/lock_holder/lock_path/pid_alive/reason/supervision/down_since_ms), `summary` (agents, children, by_estado, tokens_window, cost_usd_window, has_cost, without_samples), `agents[]` (agent_id, harness, estado, reason, confidence, model, tokens_window, tokens_total_in/out, cost_usd_window, has_cost, project_hash, display_name, agent, working_directory solo con `--with-paths`, last_sample_ms, last_seen_ms, children[]). |
| `scout status --live` | Vista en vivo local: refresca cada `--interval` releyendo el buffer (sin red); Ctrl+C restaura la terminal. |
| `scout doctor [--privacy]` | Chequeos activos agrupados: paths, hash key (existencia/permisos/fingerprint R8), daemon (lock/vida/frescura/supervisión), manifiestos (embebidos + overrides), `sources`, definiciones, procesos, NOFILE, buffer (existencia, versión, retención, observaciones de esquema) y, con `--privacy`, allowlist/redacción y `hash_key_id`. Salida `OK/WARN/FAIL/INFO`; exit 3 si hay FAIL. |
| `scout export [--format jsonl\|csv] [--json] [--csv] [--since] [--until] [--harness] [--agent] [--out]` | Volcado local del histórico (samples + samples_rollup + agents) a stdout o archivo. JSONL: cabecera `kind="export"` con `contract_version`, y filas `kind=agent|sample|rollup`. CSV: columnas union. Respeta `paths.path_policy` para `working_directory` y `display_name`: `hash` (default) no las lleva, `basename` solo carpeta, `clear` ruta completa con aviso de privacidad. Sin red. |
| `scout definitions [--type agent\|skill] [--state waiting\|in use] [--harness] [--json] [--with-paths]` | Lista definiciones descubiertas con estado derivado (waiting / in use), sesiones, certeza; `--json` incluye `moves` y `orphans`. `project`/`path` solo con `--with-paths` (LOCAL-ONLY). |
| `scout sources list` / `sources add --kind --path [--harness] [--scope]` / `sources remove` | Gestionan `sources.toml` (perímetro de descubrimiento). `remove` no borra nada en disco. |
| `scout service status` | Consulta supervisión (instalada o no), vida del daemon y caída estimada. |
| `scout version` | Versión del binario. |
| `scout completion` | Scripts de autocompletado (generado por cobra). |

**Exit codes** (estables): `0` OK, `1` error, `2` uso incorrecto, `3` estado semántico pendiente (p. ej. `status` con algún agente UNKNOWN visible, `doctor` con FAIL), `70` pánico no recuperado.

### 8.1 Etiqueta de la tabla local (`status`)
- Convención en todos los harness: `<proyecto> · <agente-o-subagente> - <id-corto>`; si la sesión raíz no tiene agente: `<proyecto> - <id-corto>`. El id corto son los últimos 5 caracteres del id nativo. Ejemplos: `managent · manager - v55Zi`, `pilates · Contact Page UI Designer - e63b7`.
- El título real (`agent_locations.title`) es LOCAL-ONLY y solo se usa como fallback si no hay proyecto conocido. `display_name` canónico (`<carpeta> <id-corto>`) es el que viaja en `--json`/export; título y nombre de subagente nunca viajan en `--json`/export.
- Columnas de la tabla: `SESSION`, `STATE`, `REASON` (texto humano), `CONF`, `MODEL`, `TOKENS`, `COST`, `LOCATION` (ruta con `~` para el home en la tabla local), `LAST SAMPLE`. Se agrupa por harness en árbol (harness → `└` sesión → `└─` hijos).
- Al final (solo tabla): secciones `── AGENTS ──` y `── SKILLS ──` con líneas por fuente/proyecto (`<proyecto> · <ruta fuente> — N in use / waiting`) y avisos de huérfanas/moves; no van en `--json`.

---

## 9. Descubrimiento de definiciones (agentes y skills)

- **Perímetro**: solo lo declarado en `~/.config/scout/sources.toml` (se siembra con defaults si falta; un `sources.toml` existente **no** se re-siembra al añadir fuentes nuevas por versión). Cada fuente: `harness`, `kind`, `scope` (`global`/`project`/`declared`), `path`. Las de scope `project` se resuelven contra cada workdir de sesión conocido (`agent_locations`); las `declared` son rutas absolutas que el usuario añade a mano.
- **Defaults actuales**:
  - opencode: `~/.config/opencode/agent`, `~/.config/opencode/skills`, `.opencode/agent`, `.opencode/skills`
  - claude-code: `~/.claude/agents`, `~/.claude/skills`, `.claude/agents`, `.claude/skills`
  - antigravity: `~/.gemini/config/agents`, `~/.gemini/config/skills`, `~/.agents/skills`, `~/.gemini/config/plugins`, `.agents/agents`, `.agents/skills`, `.agents/plugins` (los contenedores `plugins` se recorren un nivel por `<plugin>/{agents,skills}`; skills de plugin se llaman `<plugin>:<skill>`)
  - codex: `~/.codex/agents`, `.codex/agents`, `~/.codex/skills`, `.codex/skills` (`.agents/skills` es cross-tool y ya está declarado bajo antigravity; el scanner deduplica el mismo path físico)
- **Formato de escaneo**:
  - agentes: `.md` con frontmatter YAML (opencode: nombre = archivo; antigravity: `name` del frontmatter, fallback archivo/carpeta, y forma `<nombre>/agent.md`; codex: TOML `.codex/agents/*.toml` con `name`/`description` — `developer_instructions` no se guarda).
  - skills: subcarpeta con `SKILL.md` (case-insensitive); nombre del frontmatter `name` (fallback carpeta); la huella cubre todo el árbol de la carpeta (caps de 512 archivos / profundidad 12).
  - `kind` implementados: **agent** y **skill**. (`instruction`/`mcp` existen como valores del vocabulario pero no los escanea el scanner actual.)
- **Qué guarda**: solo **frontmatter/metadatos TOML + huella HMAC-SHA256 local** del contenido; nunca el cuerpo. `path`, `project`, `source_path` y `description` son LOCAL-ONLY (fuera del contrato de sync/export por defecto). La huella usa `hash.key` y **no es comparable entre máquinas**.
- **Estados derivados en lectura**:
  - `waiting`: existe en disco y ninguna sesión la usa.
  - `in use`: N sesiones usaron ese agente (vínculo workdir-aware: misma sesión con `agent` coincidente y definición bajo su workdir; solo OpenCode expone `session_v2.agent`; las skills nunca se vinculan → siempre `waiting`).
  - **huérfana**: sesión con un agente no builtin sin definición en disco (alarma; deduplicada por harness+agente).
  - **move**: misma huella en una ruta nueva (se deriva del histórico de ocurrencias ausentes/presentes).
- El daemon persiste las ocurrencias en la reconciliación; `status --live` y `status` leen/escanean según el caso (§5, §8). `scout definitions --json` expone `kind,name,harness,scope,certainty,state,sessions` (+ `project`/`path` con `--with-paths`), `moves[]`, `orphans[]`.

---

## 10. Almacenamiento: `buffer.db` (esquema 1.8)

SQLite WAL, un solo escritor (daemon/`watch --once`/migración), lectores CLI en `mode=ro` con `busy_timeout`. Tablas:

| Tabla | Rol | Notas |
|---|---|---|
| `meta` | interno | `schema_version` (1.8), `identity_version` (1), `identity_migrated`, `host_id` (hostname, estable), `hash_key_id`, `daemon_pid`, `last_reconcile` |
| `agents` | contrato | `agent_id` (`<harness>:<id-nativo>`), harness, version, `project_hash`, `parent_agent_id`, first/last seen |
| `samples` | contrato | métricas por muestra (ver §7.2); `id` = `sync_seq` |
| `samples_rollup` | contrato | agregado horario: `tokens_in/out`, `cost_usd`, `max_estado`, `samples` |
| `cursors` | contrato | cursor por fuente; `fuente` es clave relativa hasheada (nunca ruta en claro) |
| `commands` | contrato | **reservada y vacía** (canal de control futuro: pausar/cambiar modelo/desplegar) |
| `sync_outbox` | contrato | eventos push-ables; ver §12 |
| `schema_observations` | interno | registro de hashes de forma observados y contadores ok/unknown |
| `agent_locations` | **LOCAL-ONLY** | `working_directory`, `host`, `display_name`, `title` (v1.7, fallback local), `subagent` (v1.8, LOCAL-ONLY), `updated_at` |
| `dedup_sources` / `dedup_state` | **LOCAL-ONLY** | estado H1 por filas para Claude Code (dedup de usage por `message.id`); sin CWD |
| `definitions` | **LOCAL-ONLY** | identidad lógica `(kind,name)`, `description` |
| `definition_occurrences` | **LOCAL-ONLY** | copias físicas: `path`/`project`/`source_path`, `harness`, `scope`, `fingerprint`, `certainty`, `read_status`, `absent_since` |
| `definition_links` | **LOCAL-ONLY** | vínculo sesión↔definición (declarado en el esquema; el estado se deriva en lectura) |

- **Identidad**: `agent_id = '<harness>:<id-nativo>'` (contrato v1). Subagentes: Claude Code `<session-uuid>/<agentId>`; Antigravity/Codex el uuid de su propio hilo con `parent_agent_id`; OpenCode `session_v2.parent_id`. Las migraciones 1.2→1.8 son aditivas/tolerantes; el escritor migra al abrir y actualiza `schema_version`.
- **Retención**: ver §5. `samples` crudo 7 días → `samples_rollup` 365; `agent_locations`/agents sin refresco 90 días; outbox no enviado 30 días; tope global 200 MB.
- **Nada de contenido**: todas las tablas son métricas/metadatos; el canario de privacidad recorre el buffer, logs y attrs en tests.

---

## 11. Privacidad y seguridad (comportamiento real)

- **Sin contenido**: los parsers solo proyectan claves allowlisted; `content`, prompts, tool args, `thinking`, `payload` de Codex/Antigravity, etc. nunca se persisten ni se registran. El redactor de patrones actúa además sobre campos de texto que sí salen (títulos, nombres de subagente, valores de allowlist).
- **Allowlist + redacción**: cada manifiesto declara `allow`/`hash`. Campos desconocidos se descartan; `hash` (p. ej. `cwd` de Claude Code, `project_id`/`directory`) se convierte en HMAC local con `hash.key` (nunca reversible).
- **Clave local**: `hash.key` de 32 bytes en `<datadir>`, permisos de usuario; nunca está en buffer, logs, outbox ni backups por defecto; `meta.hash_key_id` permite a `doctor` detectar si cambió (R8: los `project_hash` dejan de correlacionar).
- **Tablas LOCAL-ONLY**: `agent_locations` (ruta en claro, `title`, `subagent`), definiciones (`path`, `project`, `source_path`, `description`) y dedup (`dedup_*`). **Nunca** entran en samples, attrs, `sync_outbox`, export por defecto, `--json` ni logs.
- **Lo que sí viaja por defecto en `--json`**: `display_name` = basename del proyecto + id corto (dato sensible, nunca ruta completa), `agent_id`, `harness`, estado/motivo/confianza, modelo, tokens, coste (si existe), `project_hash`. `working_directory` solo con `--with-paths`. En `export`, `paths.path_policy`: `hash` (sin rutas ni display_name), `basename` (carpeta), `clear` (ruta completa, con aviso).
- **Sin red**: no hay sockets de escucha ni conexiones salientes; `doctor`/probe de procesos leen cmdline/tablas del SO sin conectar a puertos.
- **Canario y tests**: pruebas automáticas siembran secretos falsos y verifican que no aparecen en buffer/tablas/logs; gates de presupuesto de recursos (RSS/CPU) y CI en Windows/macOS/Linux.

---

## 12. Qué tiene Scout HOY para la central y qué debe construir la central

### 12.1 Piezas que Scout ya expone y la central puede consumir
- **`host_id`** estable en `meta.host_id` (hostname del SO; también en `agent_locations.host`). No hay un `host_uuid` separado; si dos máquinas comparten hostname, el `host_id` colisiona — decisión pendiente para la central.
- **`sync_outbox`** (contrato): una fila por muestra/evento con `sync_seq` (= `samples.id`), `kind` (`sample`, `warning`, `critical`, `drift`), `payload` = JSON del `model.Sample` **ya redactado** (agent_id, ts, model, tokens, estado, confidence, attrs métricas-only; truncado a 8 KB), `ready_at`, `sent_at` (NULL). Hoy **se llena pero nadie lo envía**; retención 30 días no enviados.
- **`scout status --json`** (contrato `contract_version: 1.0`): snapshot local ya evaluado en lectura (incluye `daemon`, `summary`, `agents[]` con estados/motivos/confianza/modelo/tokens/coste, hijos anidados) — pensado para scripts locales; no incluye `title`/`subagent`/rutas salvo `--with-paths`.
- **`scout export`**: histórico completo local en JSONL/CSV (`kind=export` header con `contract_version`, filas `agent`/`sample`/`rollup`), filtros por harness/agent/since/until y `path_policy` para la parte de nombres/rutas.
- **`scout definitions --json`**: inventario de definiciones (agentes/skills) con estado derivado, `moves` y `orphans`; `project`/`path` solo con `--with-paths`.
- **Metadatos de sincronización**: `schema_version` 1.8, `identity_version` 1, `contract_version` 1.0, `hash_key_id`, `schema_observations`, `meta.last_reconcile`.
- **Documentación y pruebas**: `docs/DESIGN.md`, `docs/PRODUCT.md` (plan estratégico v1.4), este handoff; suite `go test ./...` (incluye canario, presupuesto de recursos y contrato `--json`).

### 12.2 Lo que **no** existe todavía (lo construye la central / el equipo de plataforma)
- Cliente de **push** (transporte saliente, autenticación, reintentos idempotentes, marcado de `sent_at`), servidor/API central, base de datos central, autenticación de nodos, registro de máquinas y UI web. Scout **no** abre puertos (`RN-12`) ni tiene HTTP/URL de central en configuración.
- Gestión de identidad de flota más allá de `host_id`; compartir skills entre máquinas (las huellas usan `hash.key` local y no son comparables entre hosts; requiere identidad de flota, P7/V18-8).
- Canal de comandos (`commands` está vacía y reservada), operaciones de crear/retirar/migrar agentes (Etapa 1–3), presupuestos con corte, etc.
- Coste estimado: hoy solo OpenCode aporta `cost_usd` (y en el host actual es 0 en la BD); Antigravity/Claude/Codex muestran `-`. No hay tabla de precios consumida por Scout.
- Extracción de coste real de Claude Code (`cost-state`), rollouts Codex `.jsonl.zst`, modelo de Antigravity en conversaciones solo-`.pb`, y Hermes.

### 12.3 Restricciones que la central debe respetar al integrarse
- **Nodo**: solo salida (opt-in, autenticada); nada de puertos de entrada (`RN-12`), funciona sin conexión y reintenta sin duplicar (`RF-4.02` si se implementa ese nivel).
- **Datos**: consumir solo lo que Scout ya considera compartible; **no** pedir `title`, `subagent`, `working_directory` ni definiciones `path/description` salvo decisión explícita con `path_policy` (`RN-03`, `RF-4.04`). Nunca credenciales (`RN-04`).
- **Contrato**: usar `contract_version` y `schema_version`/`identity_version` para compatibilidad; los estados siempre llevan motivo y confianza (`RN-06`); `UNKNOWN` no es un error de transporte.

---

## 13. Limitaciones conocidas (honestas, al corte)

- Hermes no implementado; no hay central, push, HTTP, UI web ni ingesta OTLP.
- Antigravity: conversaciones con solo `.pb` opaco quedan con modelo UNKNOWN; `cost_source: none`.
- Codex: `.jsonl.zst` omitido; coste no disponible; el fixture certificado cubre el camino de mensajes (las tool calls se cuentan; recertificar hash con captura real de herramientas).
- Claude Code: subagents/tool_result/resume documentales; coste no extraído.
- Definiciones: solo `agent` y `skill`; las skills nunca se vinculan a sesiones (siempre `waiting`); huellas no comparables entre máquinas; un `sources.toml` existente no recibe defaults nuevos automáticamente.
- Enlace proceso↔sesión: best-effort por directorio de trabajo; si no está, el estado degrada con confianza `estimada`.
- Etapa estratégica: `docs/PRODUCT.md` v1.4 mantiene **Etapa 0** vigente; Etapa 4 (central) requiere decisión explícita para adelantarse o un spike de pruebas.

---

## 14. Cómo probar Scout hoy

```powershell
# Compilar (Windows)
.\scripts\build.ps1 build

# Un ciclo y consulta
.\bin\scout.exe watch --once
.\bin\scout.exe status
.\bin\scout.exe status --json
.\bin\scout.exe status --live

# Diagnóstico y privacidad
.\bin\scout.exe doctor
.\bin\scout.exe doctor --privacy

# Definiciones y fuentes
.\bin\scout.exe sources list
.\bin\scout.exe definitions
.\bin\scout.exe definitions --json --with-paths

# Export
.\bin\scout.exe export --format jsonl --since 24h
.\bin\scout.exe export --format csv --out export.csv

# Instalación / desinstalación
.\bin\scout.exe install --run-now
.\bin\scout.exe service status
.\bin\scout.exe uninstall

# Pruebas
go test ./... -count=1
```

Nota: `scout.exe` es CLI; no existe instalador gráfico. En Linux/macOS los comandos equivalentes usan `./bin/scout` (o `make build`).
