# Scout — Diseño técnico · Hito 1: "Escala 1, solo local"

- **Estado:** v1.20 — 31 de diciembre de 2026 (v1.19 → v1.20: **harness `codex`** con estrategia `jsonl_rollout` — `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` + `archived_sessions/`; estado real de turno (`task_started`/`task_complete` → `turno_succeeded` / `agent_turn_failed` / `turno_en_curso` / `running_sin_avance`); subagentes por `parent_thread_id` + `agent_role` LOCAL-ONLY; título LOCAL-ONLY desde `state_5.sqlite` (`threads.title`); tokens acumulados `thread_token_usage`; `.jsonl.zst` omitido; fixture 0.180.0 real-shape + hash `ed3ed915…`; `schema_version` sin cambios (1.8); v1.18 → v1.19: **antigravity** implementado con `jsonl_brain` — dos raíces `~/.gemini/antigravity` y `~/.gemini/antigravity-ide` bajo un solo harness `antigravity`; forma verificada contra el host y registrada en `KnownSchemaHashes`; título/ubicación reales desde `agyhub_summaries_proto.pb` y modelo desde `conversations/<uuid>.db` cuando existe (`.db`/`.pb` opacos → modelo UNKNOWN honesto); `agent_locations.title` LOCAL-ONLY (esquema 1.6→1.7, migración aditiva; `--json`/export jamás llevan el título; v1.20: la tabla local usa la convención de opencode `<proyecto> · <agente-o-subagente> - <id-corto>` en TODOS los harness, el título solo es fallback si no hay proyecto); subagentes anidados bajo su padre verificado con `.system_generated/subagents/<hijo>.json` y nombre LOCAL-ONLY del descriptor (`agent_locations.subagent`, esquema 1.7→1.8); estado `turno_succeeded` derivado del último paso real del transcript (`MODEL PLANNER_RESPONSE DONE` sin `tool_calls`); `cost_source: none`; v1.17 → v1.18: **descubrimiento de definiciones** — spec «descubrimiento de definiciones» v0.1 adoptada con ajustes del owner (Camino 1: persistencia primero). Scout descubre las DEFINICIONES de agentes/skills que existen en el disco (instaladas o no, ejecutadas o no) desde un archivo de perímetro INDEPENDIENTE `sources.toml` (<configdir>; por defecto siembra las rutas conocidas de instalación de los harnesses; `scout sources add/list/remove`). Convención verificada en el host: agente = nombre del ARCHIVO (`.opencode/agent/*.md`), skill = `name` del frontmatter (`.opencode/skills/*/SKILL.md`, case-insensitive). Solo se lee el FRONTMATTER + una huella HMAC local (`hash.key`) — nunca el cuerpo (RN-03); el contenido es dato no confiable (tope de bytes, sin ejecutar/seguir referencias). El DAEMON persiste las ocurrencias en la reconciliación (~60 s, NUNCA por evento — §9.4) para que `status --live` las LEA del buffer (sin escaneo de filesystem por ciclo). Los estados se DERIVAN en lectura (nunca se almacenan): `waiting` / `in use` (enlace workdir-aware vía `session_v2.agent` — una sesión enciende SOLO la definición bajo SU proyecto) / `huérfana` (sesión corrió un agente sin definición — alarma) / `MOVED` (misma huella en ruta nueva — alarma anti-evasión, spec §6.1). `status` muestra las secciones ── SESSIONS ── / ── AGENTS ── / ── SKILLS ── (one-shot y --live con presupuesto de frame: las secciones ceden antes que el summary). Comandos nuevos: `scout sources`, `scout definitions`. Tablas nuevas del buffer (esquema 1.5→1.6, LOCAL-ONLY: `path`/`project`/`source_path`canary-sancionados, sweep de secretos): `definitions`, `definition_occurrences`, `definition_links`. Contrato `--json`: aditiva `agent` en status (1.0→1.1) + `moves`/`orphans` en definitions. `doctor` reporta el grupo `definitions` (fuentes, ocurrencias, candidatos, no-legibles, movimientos). v1.16 → v1.17: **el estado lo decide la verificación MECÁNICA, no la certificación de esquema** (decisión del owner: el usuario instala y ve el estado REAL de sus recursos desde el primer minuto) — un hash no certificado ya NO fuerza UNKNOWN `schema_unverified`: con columnas críticas presentes y lectura sana se deriva el estado real; el UNKNOWN queda solo para rotura de verdad (`schema_drift`/`source_unreadable`/`daemon_not_running`/`stale`); la certificación del hash pasa a información de AUDITORÍA (`schema_observations` + `doctor`: "format not certified"); la tabla `status` muestra los motivos en TEXTO HUMANO (`humanReasons` en el nuevo `status_layout.go`) y el layout del árbol vive en un archivo independiente (harness padre en negrita → `└` sesión → `└─` agente; la columna HARNESS se reemplazó por agrupación); v1.15 → v1.16: renombrado del producto a Scout (antes Mirlum); v1.14 → v1.15: claude-code verificado con captura real 2.1.347 (mock Anthropic, 2026-12-15); 8 tipos nuevos en `known_discarded` + hash real registrado en `KnownSchemaHashes` + nota honesta en `doctor`; v1.13 → v1.14: umbrales de consumo alineados a RF-0.10, motivos `budget_warning`/`budget_exhausted` y claves `tokens_warn`/`tokens_critical`/`cost_warn_usd`/`cost_critical_usd`, sin cambiar la lógica de evaluación; verificación + mutación-reversión obligatoria; v1.12 → v1.13: `contract_version` en todo `--json` (paso 2, RF-0.11/RNF-08): constante única `ContractVersion = "1.0"` en `internal/cli/contract.go`, declarada siempre presente (sin `omitempty`) en las 6 superficies de salida JSON — `status` (campo de `StatusView`, camino caliente y frío), `service status` (campo de `ServiceStatusView`), `doctor` (clave en el mapa de `renderDoctor`), `install`/`uninstall` (clave en el mapa de `renderSteps`), `export` (solo en la cabecera `kind="export"`; los registros de datos JSONL no la repiten, el contrato lo declara la cabecera) y `status --live` (cada evento `eventoVivo`, línea autodescriptiva); independiente del `schema_version` del buffer (no se lee del buffer); política de versiones: cambio aditivo (añadir una clave) → MINOR, cambio de significado de una clave existente o eliminación → MAJOR. Verificado con tests nuevos en `internal/cli/contract_version_test.go` (6 superficies, export cabecera-vs-registro, live por evento, independencia de `schema_version`) y prueba de mutación-reversión en `StatusView`); v1.11 → v1.12: **renombrado del producto a Mirlum** (usuario GitHub `duvango`): 118 ficheros de texto, módulo `github.com/duvango/mirlum` y `cmd/mirlum`; binario, rutas de datos, tarea programada, unidad systemd, LaunchAgent, `.gitignore` y variables `MIRLUM_*` pasan al nombre nuevo; sin migración de instalaciones ni datos de `agentwatch` (no hubo versión publicada); carpeta local del repo → `mirlum`. Verificado: 0 ocurrencias de la marca anterior, gofmt limpio, build, vet y suite `-p 1` verdes); v1.10 → v1.11: `uninstall` corrido DESDE el binario instalado ya no falla en Windows con "Access is denied": detecta el autoborrado, aparta la imagen en ejecución con rename a `<dest>.old` y difiere el borrado; el siguiente `install`/`uninstall` limpia el residuo (medido en windows/amd64, 14-dic-2026, con prueba de mutación-reversión; CI y §13 aislados con `-p 1` y paso propio: medido 11,7 s aislado vs 29,3–34,7 s con la suite en paralelo, sin cambiar umbrales); v1.9 → v1.10: Encargo 5 re-acotado del propietario — idempotencia por cursor verificada EN la misma transacción de las muestras (evidencia con test, sin corrección) y el estado de dedup H1 pasa del documento JSON `parser_state.json` al almacén POR FILAS en el buffer SQLite (`dedup_sources`/`dedup_state`, LOCAL-ONLY; migración atómica del legado + retirada del archivo; carga por demanda O(estado activo); escritura incremental por lotes; política FIFO/`__consolidated__`/cap global INTACTA); topes con nombre distinto (residente 50 MB intacto + one-shot frío con cap propio fijado con datos) y test de escalado 1/10 vs 1/5 en CI; kill -9 a mitad de barrido grande — v1.8 → v1.9: Encargo 6 del propietario — el daemon no muere en silencio: lock con `create_time` del poseedor y validación de identidad (PID reutilizado ≠ daemon), reclamo del lock huérfano documentado, pánico al log con exit 70, supervisión con reinicio automático en install/uninstall (Windows: repaso de repetición + RestartOnFailure; Linux: Restart=on-failure+RestartSec; macOS: KeepAlive SuccessfulExit=false) + `service status`, cabecera de status/doctor con la caída estimada y el estado de la supervisión; v1.7 → v1.8: Encargo 8 del propietario — repintado correcto y etiquetas honestas: el `--live` borra por línea y acota el frame al viewport medido por ciclo, recorte por ancho de terminal con regla de cedencia, columna AGENTE → SESIÓN, `med`/`est` → `medido`/`estimado`, y el último estado conocido atenuado cuando el daemon cae; revisión del mismo día: el aviso de lectura fallida entra en el presupuesto del frame y el pie se recorta al ancho — dos desbordes residuales menos, R8-R9; v1.6 → v1.7: Encargo 7 del propietario — identidad estable, una sesión una fila: `agent_id` deriva SOLO de `harness` + id nativo de sesión; migración 1.3 → 1.4; normalización de rutas de Windows antes de hashear claves; v1.5 → v1.6: punto 3 — ubicación del agente y nombre legible: tabla LOCAL-ONLY `agent_locations`, presentación de `status`, `paths.path_policy)
- **Alcance del hito:** daemon + CLI en Go, binario único estático, que descubre y reporta el estado de agentes locales de IA corriendo en **claude-code**, **opencode**, **hermes** y **antigravity**. Solo lectura. Sin central. Windows / macOS / Linux.
- **Fuera de alcance (explícito):** push a central (OTLP/ClickHouse, multi-inquilino), canal de comandos (pausar/cambiar modelo/desplegar), adapters ejecutables (WASM/subproceso) implementados, UI web embebida, ingesta OTLP.
- **Referencias obligatorias:** `managent/RESEARCH-HARNESSES.md` (landscape de harnesses; rutas de sesiones y formatos), `managent/ARCHITECTURE-FLEET.md` §1.3 (contrato de responsabilidad), §2.3 (mapeo de eventos y telemetría, límites S6a, `disk_scrape`), §3.2 (protocolo register/heartbeat/runs), §9 (riesgos y decisiones S1/S7/S11).
- **Nota sobre rutas:** todas las rutas y formatos de sesión citados provienen de RESEARCH-HARNESSES.md y de la documentación pública de cada harness. Lo no verificado contra una instalación real está marcado **[A VERIFICAR]**; el mecanismo de verificación es la suite de fixtures (§9). Los hallazgos v1.3 de claude-code (H1–H6) provienen de análisis documental/fuentes verificadas: el host de desarrollo NO tiene claude-code instalado (§12, ORD). Los hallazgos v1.4 de opencode (O1–O7) provienen de análisis empírico REAL del host (sesiones reales en `~/.local/share/opencode`). v1.5 fija las decisiones del propietario sobre ese análisis (D1–D7, C1–C5, X1–X2, G1–G2).

### Changelog v1.18 → v1.19 (antigravity: sesiones reales con título, modelo y ubicación)

Harness `antigravity` (Google Antigravity) bajo UNA id de harness con dos raíces declaradas (`~/.gemini/antigravity` desktop y `~/.gemini/antigravity-ide` IDE). Estrategia `jsonl_brain` (§3.1): lee cada `brain/<uuid>/.system_generated/logs/transcript.jsonl` completo por ciclo (tokens por paso SUMADOS, turns/tool_calls contadores, sin cursor/dedup, `hash: []`). Forma real verificada contra el host (2026-12-30) para ambas raíces (desktop `9b8f729e…`, IDE `b49e1a48…`), registradas en `KnownSchemaHashes`; `cost_source: none`.

| # | Cambio | Sección |
|---|---|---|
| AG-1 | **Metadatos laterales best-effort** (`jsonl_brain_meta.go`): `agyhub_summaries_proto.pb` (decode protobuf wire mínimo) → título real + workspace `file://` (convertido a ruta local) por conversación; `conversations/<uuid>.db` (SQLite `mode=ro`, sin checkpoint) tabla `gen_metadata` → modelo (última fila con slug no vacío; si no, última con display name). `.pb` opaco o ausente → modelo UNKNOWN (nunca inventado). | §2.4, §6.2 |
| AG-2 | **`agent_locations.title` LOCAL-ONLY** (esquema 1.6→1.7, solo `ALTER TABLE ADD COLUMN`; lectores toleran buffers 1.6 sin la columna): el título real (texto derivado del prompt, redactado por patrones) vive SOLO en `agent_locations`, y JAMÁS entra en `display_name`, samples, attrs, sync_outbox, export ni `--json` (L3 se mantiene para `display_name`). v1.20 (decisión del owner 2026-12-31): la tabla local vuelve a la convención de opencode `<proyecto> · <agente-o-subagente> - <id-corto>` en todos los harness; el título queda como fallback SOLO si no hay proyecto conocido (un título largo tapaba agente/id corto). | §5, §6.2, §7 |
| AG-3 | **Modelo** desde `gen_metadata` cruza la allowlist `model` (manifiesto antigravity) → `samples.model` (no en attrs). Ubicación (workspace) y título alimentan `agent_locations` en el ciclo caliente y en el barrido frío. | §2.4, §5 |
| AG-5 | **Estado derivado de los campos reales del transcript** (v1.19): `params.turn` del manifiesto declara la marca de turno completado verificada en el host — el ÚLTIMO paso es `MODEL` `PLANNER_RESPONSE` `status=DONE` SIN `tool_calls` (la respuesta final del modelo). Eso deriva `OK`/`turno_succeeded` (mismo significado que `idle_outcome=succeeded` de opencode). Cualquier otro paso final (paso de herramienta, `PLANNER_RESPONSE` con `tool_calls` pendientes, `USER_INPUT` sin respuesta, status no `DONE`) NO se declara éxito: aplica el fallback de recencia (`actividad_reciente` si es reciente, si no `historica`). | §2.4, §9.2 |
| AG-4 | **Subagentes anidados con nombre LOCAL-ONLY** (esquema 1.7→1.8, solo `ALTER TABLE ADD COLUMN`; lectores toleran buffers 1.7 sin la columna): el enlace padre→hijo verificado (`.system_generated/subagents/<hijo>.json`, `conversationId`) trae además `subagentDescriptor.role` (fallback `typeName`) — el nombre real del subagente. Se redacta por patrones, vive SOLO en `agent_locations.subagent` y se muestra SOLO en la tabla local siguiendo la convención del owner `<sesión> · <agente-o-subagente> - <id-corto>` (la sesión es el título real si existe, si no la carpeta del proyecto; el id corto siempre al final). JAMÁS entra en `display_name`, samples, attrs, sync_outbox, export ni `--json` (`AgentStatus.Subagent` es `json:"-"`). Enlaces colgantes/ambiguos/malformados dejan al hijo como raíz SIN nombre. | §5, §6.2, §7, §9.2 |

### Changelog v1.17 → v1.18 (descubrimiento de definiciones — spec adoptada con ajustes del owner)

Spec de referencia: «AgentWatch/Scout — Especificación: descubrimiento de definiciones» v0.1 (2026-12-12), adoptada con los ajustes del owner: superficie CLI `scout` (no agentwatch), opencode primero (rutas y vínculo de sesión ya verificados en el host), agent+skill desde el inicio (MCP/instrucciones después), escaneo profundo FUERA del subset (fase 3 opt-in), Camino 1 (persistencia primero).

| # | Cambio | Sección |
|---|---|---|
| V18-1 | **Perímetro de descubrimiento INDEPENDIENTE** (`internal/defsource`): `sources.toml` en <configdir> es el ÚNICO perímetro que scout lee (nunca escaneo global del disco — privacidad). Siembra por defecto las rutas conocidas de instalación (opencode global/project agent+skill, claude-code, antigravity global/project agent+skill, hermes placeholder). `scout sources add/list/remove`. Quitar una fuente no borra nada en disco (RN-02/RN-13). Un `sources.toml` ya existente NO se re-siembra (las fuentes nuevas se añaden con `scout sources add` o borrando/regenerando el archivo). | §3.3, §6.2 |
| V18-2 | **Detección por convención verificada** (`internal/definitions`): agente = nombre del ARCHIVO (`.opencode/agent/*.md`; el frontmatter lleva description/model/mode, NO el name); skill = `name` del frontmatter (`.opencode/skills/*/SKILL.md`, case-insensitive). Solo FRONTMATTER + huella HMAC local (`hash.key`, normalización CRLF/LF; carpeta = árbol ordenado acotado) — NUNCA el cuerpo (RN-03). Contenido = dato no confiable: tope de bytes, YAML plano (sin estructura patológica), binario/malforma → `candidato`/`unreadable`/`too_large` (RN-06). Certainty `alta` (ruta convencional) / `media` (root declarado). | §3.3, §6.2, §9.5 |
| V18-3 | **Persistencia (Camino 1)**: el DAEMON escanea+persiste ocurrencias en la reconciliación (`runCycle`, ~60 s, NUNCA por evento — §9.4; no fatal). Tablas nuevas del buffer (esquema 1.5→1.6, migración aditiva): `definitions` (identidad lógica kind+name), `definition_occurrences` (copias físicas, `path`/`project`/`source_path` LOCAL-ONLY canary-sancionados, `fingerprint`, `absent_since` full-refresh), `definition_links` (sesión↔definición). `PersistDefinitionOccurrences` (full-refresh: las borradas/movidas se MARCAN absent, no borran — history para movimiento) + `LoadDefinitionOccurrences` (tolerante pre-1.6) + `LoadDefinitionMoves` (self-join ausente⋈presente por huella, guarda de tiempo). Nada entra en samples/attrs/sync_outbox. | §5, §6.1, §9.2 |
| V18-4 | **Estados DERIVADOS en lectura** (nunca almacenados, spec §2.1): `waiting` (definición sin sesiones) / `in use` (N sesiones, enlace MEDIDO workdir-aware vía `session_v2.agent` — una sesión enciende SOLO la definición bajo SU workdir, nunca un homónimo de otro proyecto) / `huérfana` (sesión corrió un agente no-builtin sin definición — alarma usado-indefinido) / `MOVED` (misma huella en ruta nueva, spec §6.1 — alarma anti-evasión). Built-ins opencode (build/plan/general/explore) excluidos de huérfanas. | §1.5, §6.3 |
| V18-5 | **Vistas**: `status` one-shot Y `--live` muestran ── SESSIONS ── (árbol vivo) + ── AGENTS ── + ── SKILLS ── (resumen por fuente/proyecto, una línea cada uno; v1.19: agrupado por la RUTA DE FUENTE declarada — p. ej. `global · ~/.gemini/config/plugins`, `global · ~/.agents/skills`, `Dondo · .agents/agents` — para distinguir DÓNDE vive cada definición y poder hacer seguimiento; las declaradas muestran `project · declared · <ruta>` con `~` para el home; las filas antiguas sin fuente caen al rótulo histórico `proyecto · scope`). El detalle por NOMBRE de cada definición (con su ruta completa) vive en `scout definitions`; las secciones de `status` quedan compactas (una línea por fuente/proyecto con conteos). `--live` LEE del store (ocurrencias persistidas + sesiones del view → LinkAndDerive), SIN escaneo de filesystem por ciclo (§9.4); las secciones entran en el presupuesto de frame (ceden enteras antes que el summary; header/footer/tabla siempre quedan; con `defLines=nil` el frame es EXACTAMENTE el anterior — goldens/residue intactos). `scout definitions` (registro completo + `--type/--state/--harness`, `--json` con `moves`/`orphans`, paths solo con `--with-paths`). | §7 |
| V18-6 | **Contrato `--json`**: aditiva `agent` en status (V17-4, 1.0→1.1) + `moves`/`orphans`/`project` en definitions (paths LOCAL-ONLY gobernados por `--with-paths`). Slices vacíos → `[]` (nunca null). | §7, RF-0.11 |
| V18-7 | **doctor**: grupo `definitions` (fuentes declaradas, ocurrencias persistidas, candidatos, no-legibles, movimientos). Nunca FAIL (el descubrimiento es bonus; el reporte de estado es el contrato). | §7 |
| V18-8 | **Privacidad**: `path`/`project`/`source_path` LOCAL-ONLY (canary-sancionados en `definition_occurrences`, sweep de secretos); la huella con clave local NO es comparable entre máquinas (P7 — límite explícito de la comparación entre equipos hasta la etapa de flota/central). Canario ampliado (§11.1 de la spec): la tabla nueva se barre. | §6.2, §9.2 |

**Límite honesto (V18-8/P7):** las huellas con clave local no permiten correlacionar definiciones ENTRE máquinas — la visión de flota/central (el gerente compara equipos) requerirá una identidad de flota futura. El subset local (una máquina) está completo.

### Changelog v1.16 → v1.17 (el estado sale del dato, no de la certificación — decisión del owner)

| # | Cambio | Sección |
|---|---|---|
| V17-1 | **El estado lo decide la verificación MECÁNICA, no la certificación de esquema.** Un hash desconocido (formato NO certificado) ya NO fuerza UNKNOWN `schema_unverified`: con las columnas críticas presentes y la lectura sana se deriva el estado REAL (E1/H5). El gate UNKNOWN queda solo para la rotura de verdad: columna crítica faltante / tasa de líneas no reconocidas sobre umbral (`schema_drift`), fuente ilegible (`source_unreadable`), `daemon_not_running`, `stale`. Racional (owner): el usuario instala scout y ve el estado real de sus recursos desde el primer minuto; un harness que actualiza su formato (añade columnas inofensivas — opencode las añade inline, O4) no debe convertir el producto en un muro de UNKNOWNs que el usuario no puede accionar. "El formato manda sobre el dato" → "el dato manda sobre el formato, con la incertidumbre escrita en la auditoría". Riesgo residual aceptado: una columna que mantiene nombre y cambia de significado no es detectable por ningún mecanismo automático (ni por hash — que igual exigiría re-verificación humana); las defensas son tipos + cero errores de parseo + umbral de líneas no reconocidas. | §1.1 p6, §1.5, §9.5 |
| V17-2 | **El hash es bitácora de auditoría, no gate de estado.** `schema_observations`/`SchemaKnown`/`KnownSchemaHashes` siguen registrando la certificación (fixture verificada vs shape observado); `doctor` reporta "format not certified" en vez de "honest UNKNOWN until a real capture". `schema_unverified` PERMANECE en el contrato solo para muestras persistidas por scouts anteriores (compatibilidad — el loop de re-muestreo lo sustituye por el estado real). Registrar un hash verificado deja de ser necesario para que el usuario vea estados reales: es la mejora de calidad que sube la confianza del informe, no un desbloqueo. | §9.5, §5, doctor |
| V17-3 | **La tabla `status` habla humano y el layout vive en un archivo independiente.** Los motivos del contrato se traducen en la presentación (`humanReasons` en `status_layout.go`: "recent activity", "scout daemon stopped", "format changed", "no recent data"…); el contrato exacto y `--json` NO cambian. Mismo archivo: el árbol harness → sesión → agente (harness como fila PADRE en negrita — la columna HARNESS se reemplazó por agrupación alfabética; `└` para sesión; sangría + `└─` para agente). Regla del owner: cambiar el aspect de la tabla = tocar solo `status_layout.go`. | §7, status_layout.go |
| V17-4 | **La tabla muestra el agente que corrió cada sesión** (decisión del owner): etiqueta humana `<proyecto> · <agente> - <id-corto>` — la sesión va PRIMERO (la sesión dispara al agente, no al revés) y el id corto SIEMPRE al final separado por ` - ` (reconocible). Sin agente → `<proyecto> - <id-corto>`; sin ubicación → display canónico / id nativo (degradación elegante, nunca invención). Dato ya extraído (`session_v2.agent` viaja en los attrs de la muestra — `AgentStatus.Agent`, camino caliente y frío); el `display_name` canónico NO cambia. Contrato `--json`: clave ADITIVA `agent` (omitempty) → `ContractVersion` **1.0 → 1.1** (política: aditivo = MINOR). Helper `agentloc.SessionLabel`. BACKLOG (Nivel 2): cruce con las DEFINICIONES de agente (`<workdir>/.opencode/agent/*.md` proyecto, `~/.config/opencode/agent/*.md` global; solo frontmatter por privacidad) — "definida, no usada" / "usada, sin definición" / built-in. | §7, §5 (attrs), status_layout.go, agentloc |

### Changelog v1.14 → v1.15 (claude-code verificado con captura real)

| # | Cambio | Sección |
|---|---|---|
| C1 | **Implementación: 8 tipos nuevos en `known_discarded` del manifiesto claude-code + hash real registrado + nota doctor.** `internal/harness/manifest/manifests/claude-code.yaml`: `api-request-route`, `queue-operation`, `atis-latch`, `last-prompt`, `cost-state`, `api-request-shape`, `api-request-blob`, `api-request` pasan de documentales a VERIFICADOS con la captura real 2.1.347 (mock Anthropic, 2026-12-15); cabecera del manifiesto pasa de `schema_unverified` a verificado; `cost_source` se mantiene (`none`, con nota de que `cost-state` expone coste real y es feature aparte). `internal/daemon/pipeline.go`: `KnownSchemaHashes` registra `3876ed14…` (claude-code 2.1.347) junto al de opencode; se conserva la entrada opencode. `internal/cli/doctor.go`: la nota WARN de claude-code pasa de `schema_unverified` a "verificado con captura real 2.1.347 (2026-12-15); subagents/tool_result/resume siguen documentales (§12 paso 7)". | §3.3, §9.5, internal/daemon, internal/cli |
| C2 | **Verificación + mutación-reversión.** Nuevo test `TestCapturaRealClaudeCodeVerificada` en `internal/harness/parse/jsonl_captura_real_test.go` sobre la captura real (`testdata/fixtures/claude-code/2.1.347-capture/`): aserta `SchemaHash == 3876ed146c55a761a4174c23101482f6745e4107b86ab57275d4ae574fc02881`, `SchemaKnown == true`, `SchemaIssue == ""`, la única fuente con `UnknownLines == 0` y `ParseErrors == 0`, `estado != UNKNOWN` y `confidence == measured`. Mutación-reversión 1: eliminar `api-request-route` de `known_discarded` → el test falla (`unknown_lines = 2`); restaurar → verde. Mutación-reversión 2: vaciar la entrada del hash en `KnownSchemaHashes` → el test falla (`SchemaKnown == false`); restaurar → verde. | §9, internal/harness/parse |

### Changelog v1.15 → v1.16 (renombrado Mirlum → Scout)

| # | Cambio | Sección |
|---|---|---|
| R1 | **Renombrado del producto de Mirlum a Scout** (usuario GitHub `mirlum`): módulo Go `github.com/mirlum/scout`, `cmd/scout`, binario, rutas de datos, tarea programada, unidad systemd, LaunchAgent, `.gitignore` y variables de entorno `SCOUT_*`. Sustitución mecánica verificada; sin migración de instalaciones ni datos; `Mirlum Tools` se conserva como marca sombrilla y la mención histórica del renombrado a Mirlum (v1.11 → v1.12) se mantiene en este changelog. | §8, §9 |
| R2 | **Verificación del renombrado**: `gofmt -l -s .` limpio, `go build ./...`, `go vet ./...` y `go test -p 1 ./... -count=1` verdes; `go test -c` de `internal/cli` para linux/amd64 y darwin/arm64; matriz de 5 destinos (§8.3). Los tres golden frames del `--live` se regeneraron con `-update`: el diff es solo la cabecera y el punto de corte por ancho (`scout` es 1 carácter más corto que `mirlum`). No cambian umbrales, contrato CLI/JSON, comportamiento ni dependencias | §9 |

### Changelog v1.10 → v1.11 (uninstall: autoborrado del binario en Windows)

| # | Cambio | Sección |
|---|---|---|
| U1 | **`uninstall` corrido desde el propio binario instalado** (defecto observado en uso real) ya no falla: `removeBinaryStep` detecta `self == dest` (`os.Executable` resuelto, con fallback por ruta plegada y exigiendo que `dest` exista) y, SOLO en Windows, APARTA el binario con rename a `<dest>.old` — el SO permite renombrar la imagen en ejecución pero NO borrarla — y deja el borrado diferido. Si `<dest>.old` sigue bloqueado por otro proceso, Windows no permite renombrar encima: se usa `<dest>.old-<pid>` (jamás exit 3 por esa causa). `cleanStaleBinary` (al empezar `install`/`uninstall`) borra los residuos. La carpeta se elimina SOLO si quedó vacía y es la EXCLUSIVA de Scout (`%LOCALAPPDATA%\scout-bin`): en POSIX `dest` vive en `~/.local/bin`, compartida, y no se toca. POSIX no cambia: el unlink de la imagen en ejecución es válido. MEDIDO en windows/amd64, 14-dic-2026: corrida desde el binario instalado = antes FAIL exit 3, ahora OK exit 0 + residuo `scout.exe.old`; la corrida siguiente lo borra (0 residuos) | §7 |
| U2 | **Pruebas de mutación-reversión** (`uninstall_self_test.go`): inyectan la semántica del SO vía `removeBinaryFile`/`renameBinaryFile` y FALLAN si el código vuelve a `remove(dest)` o al borrado incondicional de la carpeta. `TestUninstallAutoborradoAparta` (no llama a remove(dest)), `TestUninstallAutoborradoResiduoDiferido` (residuo bloqueado → OK + limpieza posterior), `TestUninstallAutoborradoResiduoBloqueado` (`.old` bloqueado → nombre único por PID, sin exit 3), `TestUninstallRenameFallaEsFailHonesto` (rename imposible → FAIL con «OTRA copia», estado honesto), `TestUninstallNoBorraCarpetaCompartida` (carpeta no exclusiva sobrevive) y `TestUninstallBorraDesdeOtraCopia` (camino normal) | §9.2 |
| U3 | **Aislamiento de las mediciones** (el §13 fallaba por contención, no por regresión): `go test ./...` pasa a `-p 1` en Makefile, `scripts/build.ps1` y CI, y el §13 corre en un paso PROPIO de CI, excluido de la suite de corrección junto con `TestResourceBudget` y `TestEscaladoPicoAcotado` (esos dos ya tenían paso propio; ahora tampoco se ejecutan dos veces). MEDIDO en windows/amd64, 14-dic-2026: camino frío **11,7 s aislado** vs **29,3–34,7 s con la suite en paralelo**; con `-p 1` la suite de corrección sale verde sin contención entre paquetes. Los umbrales y caps NO cambian (A4 intacto): solo deja de medirse bajo contención autoinducida | §9, CI |

**Nota de honestidad:** el defecto se reprodujo dos veces en uso real (mensaje `no se pudo borrar ...: Access is denied.`) y la causa NO era un proceso residente: el uninstall se estaba borrando a sí mismo. La verificación es la corrida real de arriba, no una suposición.

### Changelog v1.11 → v1.12 (renombrado del producto a Mirlum)

| # | Cambio | Sección |
|---|---|---|
| R1 | **Renombrado del producto y del repositorio a Mirlum** (usuario GitHub `duvango`): 118 ficheros de texto; `cmd/agentwatch` → `cmd/mirlum`; módulo Go `github.com/duvango/mirlum` (antes placeholder `agentwatch`) con todos los imports actualizados; binario, `%LOCALAPPDATA%\mirlum-bin`, datadir y config dir, tarea programada `mirlum`, `mirlum.service`, `com.mirlum` y variables de entorno `MIRLUM_*`. Sustitución mecánica verificada: **0 ocurrencias** de la marca anterior (case-insensitive) en el árbol de texto; los fixtures SQLite de `testdata/` se escanearon por bytes y no contenían la marca. **Sin migración**: no hubo versión publicada ni instalación de terceros; los datos de una hipotética instalación previa (`agentwatch`) quedan intactos y no se leen. La carpeta local del repo pasa a `mirlum` (el módulo no depende del path de disco) | §8, §9 |
| R2 | **Verificación del renombrado**: `gofmt -l -s .` limpio (se reordenaron los imports que el cambio de módulo descolocó), `go build ./...`, `go vet ./...` y `go test -p 1 ./... -count=1` verdes. Los tres golden frames del `--live` se regeneraron con `-update`: el nombre nuevo es 4 caracteres más corto y cambia dónde corta el recorte por ancho (60/80 columnas); el diff es solo la cabecera y ese punto de corte. No cambian umbrales, contrato CLI/JSON, comportamiento ni dependencias | §9 |
| R3 | **Docs alineadas**: README cita `docs/DESIGN.md` v1.12 y el módulo real (ya no el "placeholder"); títulos y prosa usan "Mirlum" fuera de los comandos y rutas. `docs/PRODUCT.md` ya estaba renombrada en v1.2 | §8, §9 |

### Changelog v1.13 → v1.14 (umbrales de consumo alineados a RF-0.10)

| # | Cambio | Sección |
|---|---|---|
| D1 | **Implementación: renombrado de motivos y claves de umbrales, sin cambiar la lógica.** `internal/aggregate/aggregate.go`: motivos `budget_warning` (WARNING) y `budget_exhausted` (CRITICAL) en `BudgetEval` (líneas 190,193,196,199). `internal/config/config.go` struct `Thresholds`: claves `tokens_warn`/`tokens_critical`/`cost_warn_usd`/`cost_critical_usd` (campos `TokensWarn`/`TokensCritical`/`CostWarnUSD`/`CostCriticalUSD`), 0 = desactivado. `internal/daemon/daemon.go` y `internal/config/doc.go` alineados a las nuevas claves. Se mantienen: evaluación por ventana (delta, no acumulado), solo-eleva, umbral por sesión sobre `status.active_window`, desactivados por defecto, sin tocar umbrales/caps de resbudget (RSS/CPU), ni `schema_version` del buffer, ni dependencias, ni red. Tests: `internal/config/config_test.go` (4 claves parsean, default 0), `internal/aggregate/aggregate_test.go` (motivos nuevos exactos), `internal/daemon/daemon_test.go` (end-to-end: default 0 sin estado; umbrales config elevan WARNING/CRITICAL). | §1.5, internal/aggregate, internal/config, internal/daemon |
| D2 | **Verificación + mutación-reversión obligatoria.** Gate verde: `gofmt -l -s`, `go build`, `go vet`, `go test -p 1 ./internal/config ./internal/aggregate ./internal/daemon ./internal/cli`, `go test -c` de `internal/cli` para linux/amd64 y darwin/arm64. Mutación-reversión en `aggregate.go`: literal `budget_warning` → `presupuesto_warning` hace fallar el test de aggregate por valor (motivo ≠ "budget_warning"); restaurar vuelve a verde. Mutación-reversión en `config.go`: tag `tokens_warn` → `warning_tokens_window` hace fallar el test de config (clave desconocida, D8); restaurar vuelve a verde. | §9, CI |

### Changelog v1.12 → v1.13 (contract_version en todo --json)

| # | Cambio | Sección |
|---|---|---|
| C1 | **Implementación de `contract_version` en todo `--json` (RF-0.11 / RNF-08):** constante única `ContractVersion = "1.0"` en `internal/cli/contract.go` (versión del contrato de salida CLI, independiente de `schema_version` del buffer; aditivo → MINOR, cambio de significado/eliminación → MAJOR). Declarada siempre presente (sin `omitempty`), nombre exacto `contract_version`, valor `ContractVersion`, en las 6 superficies de salida JSON: `status` (campo de `StatusView`, camino caliente y frío), `service status` (campo de `ServiceStatusView`), `doctor` (clave en el mapa de `renderDoctor`), `install`/`uninstall` (clave en el mapa de `renderSteps`), `export` (solo en la cabecera `kind="export"`; los registros de datos JSONL no la repiten — el contrato lo declara la cabecera) y `status --live` (cada evento `eventoVivo`, línea autodescriptiva). Sin tocar umbrales, caps, comportamiento, dependencias ni `schema_version` del buffer | §7, internal/cli |
| C2 | **Verificación y prueba de mutación-reversión:** tests nuevos en `internal/cli/contract_version_test.go` que ejercitan la ruta REAL de las 6 superficies (incluido el comando `uninstall --json` completo con entorno aislado, y `install --json` en Windows con binario falso y PATH en memoria) y exigen `contract_version == "1.0"` en la salida decodificada (incluye `export`: la cabecera `kind="export"` la lleva y un registro `kind="sample"` NO; `status --live`: cada evento lo lleva; e independencia: `status --json` devuelve `contract_version` aunque el buffer tenga otro `schema_version`, pues no se lee del buffer). Mutación-reversión de COMPORTAMIENTO en las 6 superficies: vaciar la asignación (o quitar la clave del mapa) en `computeStatusHot`, `runServiceStatus`, el mapa de `renderDoctor`, el de `renderSteps`, la cabecera de `export` y el evento de `--live` hace fallar cada test por valor (`contract_version = ""`, want `"1.0"`); restaurar vuelve a verde. El campo se declara al FINAL de cada struct para no alterar el orden de las claves JSON ya existentes | §7, §9 |

### Changelog v1.9 → v1.10 (Encargo 5 re-acotado: cursor-en-tx, dedup por filas, topes duales, escalado y seguridad)

| # | Cambio | Sección |
|---|---|---|
| T1 | **Idempotencia por cursor VERIFICADA en la misma transacción que las muestras** (req 1 — evidencia, no corrección): el upsert de `cursors` vive DENTRO del mismo `WithTx` que muestras/rollup/outbox/locations (`store.PersistCycle`, UN commit — §5 "un ciclo = un commit"); NO existía un segundo paso separado. Evidencia: test `TestCursorAvanzaEnLaMismaTxQueLasMuestras` — un fallo inyectado a mitad de la tx hace ROLLBACK TOTAL (el cursor no avanza sin sus muestras); un kill -9 a mitad de tx deja páginas sin commit que la próxima apertura del WAL descarta (no hay punto intermedio observable: la garantía es la atomicidad del commit). El estado de dedup (lote por target) va DESPUÉS del commit por diseño (frontera del paso 3/4) y su ventana está cubierta por idempotencia — verificado con `TestCrashEntreCommitYIngestEsIdempotente`: pérdida TOTAL del lote → reinicio → el rollup no crece (el cursor gobierna el re-leer) y la actividad nueva cuenta exactamente su consumo | §5, §6.1 |
| T2 | **Estado de dedup H1 en SQLite POR FILAS** (req 2): tablas `dedup_sources` (fila-meta por fuente) + `dedup_state` (UNA fila por `(fuente, message.id)` con su `ord` FIFO) — ya no el documento JSON `parser_state.json`. LOCAL-ONLY (como `agent_locations`: fuera del contrato de sync; el CWD JAMÁS se persiste, §6.2). **Esquema por (fuente, id)**: el dedup es por message.id DENTRO de una fuente y la consolidación FIFO del cap evicta por id — una fila por id permite upserts/deletes INCREMENTALES (dif de la pasada contra el estado previo; jamás se materializa el árbol — hereda la garantía del Save streaming que reemplaza) y el orden FIFO vive como columna (`ord`, secuencia por fuente `next_ord`). La POLÍTICA (caps 512/32768, consolidación FIFO, `__consolidated__`, rebuild de mapas) NO cambia. **Carga por demanda**: el arranque no carga nada; `State(fuente)` hace el SELECT solo cuando el ciclo toca la fuente — O(estado activo), no O(histórico). **Migración**: el JSON legado v2 se importa a las filas en UNA tx atómica del buffer en el primer arranque y el archivo se RETIRA (sin fallback de lectura — evita re-importaciones dobles; si la migración falla el archivo se conserva y el error se reporta en cada arranque); v1 (claves rel, inservible) se descarta y se retira. La consolidación de fuentes SOLO-en-SQL (dormidas) va por SQL (`ConsolidateDedupSource` — el detalle dormido jamás sube a memoria). schema_version 1.4 → 1.5 | §5, §6.1, §6.2 |
| T3 | **File-id nuevo → re-parse completo** (req 6): un cursor heredado con file-id DISTINTO al observado (delete+recreate del transcript; file-id nativo de Windows/NTFS) ya no se lee a mitad de archivo: el wiring detecta el desajuste tras el scan y re-parsea esas fuentes desde 0 con estado fresco — el estado de dedup de la fuente se OLVIDA en el almacén (`Forget`: borra filas y fila-meta) y el re-parse escribe solo el estado del archivo nuevo; verificado con `TestDedupForgetPurgarLoteConsolidacion` (Forget descarta también los lotes de consolidación encolados por cargar: sin el fix el acumulado del archivo viejo sobrevivía en el archivo nuevo) | §6.1 |
| T4 | **Dos topes con nombre distinto, ambos en config** (req 3): `resbudget.rss_max_mb = 50` (residente, INTACTO — prohibido relajar) y `resbudget.rss_once_max_mb = 46` (one-shot en frío, cap PROPIO fijado con datos: pico one-shot MEDIDO a escala completa §9.4 con el almacén por filas = **42.6–43.1 MB** — `TestResourceBudget`, `SCOUT_RESBUDGET_SCALE=1/1`, 3 corridas, windows/amd64, 8-dic-2026; 46 MB sobre el peor 43.1 da ~6.7 % de margen para ruido del GC/runner). Ambos consumidos por `TestResourceBudget` con la aserción DUAL intacta (R9): el escenario A usa el cap one-shot; reposo/tormenta/ciclos y el pico global siguen bajo el cap residente de 50 MB (MEDIDO en las mismas corridas: tormenta 31.4–32.2 MB, ciclos RSS mínima de las ventanas 2..N en 38.9–42.0 MB (extremos de 3 corridas; delta por corrida 1.1–3.1 MB), pico global 42.6-43.1 MB; son los números de ESTE runner — entre runners varían) | §9.4 |
| T5 | **Test de escalado en CI: 1/10 vs 1/5** (req 4): `TestEscaladoPicoAcotado` corre el one-shot a 1/10 y 1/5 del árbol §9.4 en el MISMO runner y con el MISMO binario real (calentamiento descartado por escala: la PRIMERA ejecución paga el ejecutable en el working set) y aserta `pico(1/5) ≤ pico(1/10) + 10 MB`. Cada corrida MEDIDA usa un datadir LIMPIO (cursor a 0): con los cursores persistidos el one-shot no re-lee y el pico medido era el arranque + contabilidad del cursor, no el ESCANEO. MEDIDO con datadir limpio (windows/amd64, 8-dic-2026): 1/10 = 100 sesiones / 5.9 MB de árbol → **22.7 MB**; 1/5 = 200 sesiones / 23.8 MB → **29.1–30.0 MB**; delta **+6.3–7.6 MB** (margen fijo de 10 MB: ~1.3× de holgura y menor que la mitad del árbol duplicado). El escalado es acotado/sublineal por diseño: el pico es el escaneo y el estado vive por filas en SQL. Paso propio en `ci.yml` (job `test`) | §9.4 |
| T6 | **kill -9 REAL a mitad de barrido** (req 5): `TestKill9AMitadDeBarridoGrande` con el binario REAL y `taskkill /F` (Windows; SIGKILL en POSIX) mata el proceso a mitad del primer ciclo — sincronizado por señal OBSERVABLE (hay filas en `samples` pero menos que sesiones del fixture), no por sleep — sobre un fixture sintético de escala media (10 slugs × 20 sesiones × 2000 líneas); reinicio → compara con una ejecución SIN interrupción: mismas fuentes/agentes/totales, sin duplicados ni huecos. MEDIDO (windows/amd64, 8-dic-2026): kill con **20/200** muestras persistidas (target 1 de 10); tras reiniciar, 200 agentes / 200 cursores / rollup 282.800.000-48.800.000 tokens IDÉNTICOS a la referencia, 220 muestras (+20 del ciclo reanudado, delta 0) y 0 duplicados/0 huecos | §9.3 |
| T7 | **Poda del almacén de dedup por retención** (req 6): fuentes sin toque por `retention.agent_idle_days` (90 d) se podan al Compact (`store.PruneDedupStale`) — una fuente del almacén se toca en cada pasada que la escanea; una fila vieja es de una fuente muerta y su acumulado ya vive en las samples. La política FIFO/consolidación NO cambia | §6.1 |

**Nota de honestidad (revisión del 8-dic-2026):** la primera redacción de esta tabla citaba pico one-shot 43.1 MB, tormenta 32.3 MB y ciclos 25.0 MB como si fueran mediciones. NO había corrida registrada que los respaldara: se sustituyen por los números MEDIDOS en esta sesión (pico one-shot 42.6–43.1 / tormenta 31.4-32.2 / ciclos 38.9–42.0 MB (extremos de 3 corridas; delta por corrida 1.1–3.1 MB), 3 corridas con la primera ventana del escenario D descartada, arriba). T4, T5 y T6 no existían en código ni en CI cuando se escribió esa redacción; ahora existen con tests ejecutados (`TestResourceBudget`, `TestEscaladoPicoAcotado`, `TestKill9AMitadDeBarridoGrande`).

### Changelog v1.8 → v1.9 (Encargo 6: el daemon no muere en silencio)

| # | Cambio | Sección |
|---|---|---|
| S1 | **Lock con PID + fecha + `create_time`** (req 2): `writeHolder` escribe `PID <pid> <fecha> ct=<create_time_ms>` (gopsutil `Process.CreateTime`, ya en el árbol D3; si no está disponible, formato anterior PID+fecha). La validación del poseedor compara AMBOS: un PID reutilizado por otro programa (hora de creación ≠ a la del lock) NO pasa por daemon activo — verificado con test de proceso dummy y de PID vivo con hora distinta. `holderIsScout` (uninstall, jamás matar un PID arbitrario) usa la MISMA validación (`daemon.HolderMatches`) | §1.4 |
| S2 | **Reclamo del lock huérfano documentado** (req 1): el lock del kernel se libera al morir el proceso (C2, crash-safe) — un `watch` nuevo RECLAMA un lock huérfano (PID muerto en el archivo) sin intervención, porque `acquireLock` solo falla si un proceso VIVO lo posee; el archivo es registro. Test `TestLockHuerfanoSeReclama`. Un lock con poseedor VIVO que no es Scout NUNCA se reclama (ErrDaemonEnUso claro) | §1.4 |
| S3 | **Pánico al log + exit 70** (req 3): el recover de main escribe el pánico AL LOG del sink (`<datadir>/scout.log`) y a stderr, y termina con **exit 70 (BSD sysexits EX_SOFTWARE)** — antes: solo stderr y exit 2 (medido empíricamente antes de tocar código). POLÍTICA §6.2: mensaje del pánico + stack REDUCIDO (primeras 12 tramas, `paquete.función` + `file:line`), valores de argumentos del stack DESCARTADOS (hex del runtime: jamás contenido) y home del usuario → `~`; el canario §9.2 barre el mismo archivo. Gancho de test `SCOUT_FORCE_PANIC` (sin comando nuevo) | §6.2 |
| S4 | **Supervisión con reinicio automático — SIN comandos duplicados** (req 4): los `install`/`uninstall` EXISTENTES ganan la supervisión; NADA nuevo para instalar/quitar. Windows: la definición XML de la tarea se PARCHEA (función pura golden-testeada) y re-registra con `schtasks /Create /XML`: **repaso del trigger cada 1 min (indefinido) + RestartOnFailure 3×1m + ExecutionTimeLimit PT0S (sin tope de 72 h que mataría al daemon) + IgnoreNew + batería**. HALLAZGO MEDIDO en el host: `RestartOnFailure` NO dispara con exit code ≠ 0 del programa (comportamiento del Programador, verificado con experimento controlado) — el repaso por repetición ES el mecanismo que relanza (verificado: proceso asesinado con `taskkill /F` → nuevo PID del mismo exe a los ~40 s). Fallback sin re-registro: `Set-ScheduledTask` (RestartOnFailure básico, WARN honesto de que falta el repaso). Linux: unidad con `Restart=on-failure` + `RestartSec=5s` [A VERIFICAR por CI: la ejecución real de systemctl]. macOS: KeepAlive ajustado a la semántica de reinicio al fallar (`SuccessfulExit=false`; el `<true/>` plano del scaffold repetía también las salidas limpias) [A VERIFICAR por CI: launchctl]. **`scout service status`**: el ÚNICO comando nuevo — consulta supervisión + vida del daemon + caída estimada (tabla + `--json`); doctor añade el check "supervisión (Encargo 6)" | §7, §1.4 |
| S5 | **"Lleva caída desde hace X" + supervisión en la cabecera** (req 5): `status`/`doctor`/`--live` indican, con el daemon caído, desde cuánto lleva caído — fuente honesta: la ÚLTIMA ESCRITURA del buffer (mtime más reciente de buffer.db / buffer.db-wal; el daemon es el ÚNICO escritor, D5: la marca es un LÍMITE SUPERIOR de la caída — si el buffer estaba en reposo, la muerte es posterior; la redacción lo declara "est.") — y `supervisión: instalada (reinicio automático)` / `no instalada (corre scout install)`. La supervisión se sondea UNA vez por invocación (el --live la reutiliza: un subprocess por ciclo rompería el §9.4); `meta.daemon_pid` queda como fila de respaldo sin lock (C2) | §7, §1.5 |
| S6 | **JSON aditivo**: `daemon.supervision` y `daemon.down_since_ms` en el `status --json` (nuevas claves, nada publicado cambia); `service status --json` lleva `supervision`/`daemon`/`down_since_ms` | §7 |

### Changelog v1.7 → v1.8 (Encargo 8: repintado correcto y etiquetas honestas)
| # | Cambio | Sección |
|---|---|---|
| R1 | **Diagnóstico confirmado con búfer de pantalla virtual** (test `live_residuo_test.go`): la mecánica anterior (cursor-home + clear-below sin `\x1b[K`, sin tope de altura) dejaba RESIDUO en ambas familias de terminal — colas horizontales de líneas más largas del frame anterior (el `'hace 19.8h· Ctrl+C para salir)'` del propietario) y, con 12 raíces × hijas, SCROLL (el frame hace 100+ líneas contra un viewport de 30) que deja filas del frame anterior ('hace 3m') fuera del alcance del clear-below. NO eran otra fuente de datos: contra UNA ejecución de `status --json` las edades son frescas y hay UNA fila por sesión — las filas viejas en pantalla eran el frame anterior | §7 |
| R2 | **Repintado correcto del `--live`** (prescripción tal cual): cada línea del frame va seguida de `\x1b[K`; al terminar el frame, `\x1b[0J` borra lo que sobre debajo (jamás `\x1b[2J`); el frame JAMÁS excede la altura de la terminal (presupuesto contra el viewport medido EN CADA CICLO — sin consola medible: 120×24); con más filas de agentes que las que caben, primeras N y contador honesto `… +N filas más` (la paginación no existe sin teclado y el scroll está prohibido por el residuo que produce); fin de línea del frame = CRLF explícito (un `\n` suelto NO vuelve a la columna 0 en xterm/Windows Terminal bajo VT) | §7 |
| R3 | **Recorte por ancho de terminal** con regla de cedencia: FLEXIBLES en orden UBICACIÓN → MODELO → TOKENS → ÚLTIMA MUESTRA → SESIÓN; ESTADO/MOTIVO/CONF NUNCA se recortan; si aún no cabe se descartan columnas ENTERAS de derecha a izquierda (ÚLTIMA, UBICACIÓN, COSTO, TOKENS, MODELO, HARNESS — jamás las protegidas) y como última defensa la línea se recorta al ancho (terminales < ~65 columnas). La medición IGNORA los ANSI (`visibleLen`); `status` one-shot con TTY recorta con la MISMA regla, en pipe sale la fila completa. ÚLTIMA MUESTRA compacta (`40s`/`19.9h` — el prefijo `hace ` repetía el título de la columna) | §7 |
| R4 | **Columna AGENTE → SESIÓN** (req 4): lo que lista la tabla son SESIONES de harnesses (una sesión, una fila — identidad v1), no definiciones de agentes. El `--json` NO cambia (usa `display_name`; sin renombrar claves publicadas, sin subir `schema_version`) | §7 |
| R5 | **CONF muestra la palabra completa** `medido`/`estimado` (req 5: `med` se leía como "medio"; el `--json` ya traía la palabra completa y no cambia) | §7 |
| R6 | **Daemon caído → último estado conocido ATENUADO** (req 6): la condición global va UNA VEZ en la cabecera; en las filas el estado sigue UNKNOWN con su motivo y la tabla AÑADE el estado persistido con su edad (`UNKNOWN (OK hace 20 h)`, en gris) — información adicional de presentación (`json:"-"`), NUNCA sustituto del estado; el contrato §1.5 NO cambia | §7, §1.5 |
| R7 | **NO_COLOR y salida redirigida** intactos: sin terminal no hay frames (modo delta) y sin color jamás salen ANSI (los tests de color cubren también la celda compuesta del R6); el recorte con terminal no medible usa el default 120×24 del encargo | §7 |
| R8 | **Revisión — dos desbordes residuales del frame corregidos** (repro en el oráculo del búfer virtual, `live_residuo_test.go`): (a) la línea de aviso (lectura fallida) no contaba en la cesión de resumen/eventos ni en `filasDisp` — el frame desbordaba `usable` en exactamente 1 línea y la guardia final recortaba el PIE: la edad de los datos desaparecía justo en el ciclo de fallo; (b) el pie no pasaba por `línea(s, ancho)` — con la tabla llena y un pie más ancho que la terminal el wrap añadía una fila física y el `\r\n` final empujaba un SCROLL, con residuo fuera del alcance del clear-below | §7 |
| R9 | **Revisión — alineaciones menores**: expectativa de 60 columnas corregida (CONF puede recortarse por debajo de ~65 con la celda compuesta atenuada — R5/9ebade7 afirmaban "CONF completos a 60"; ver R8/§7); contador del --live acortado sin palabra cortada a 120 (`… +N filas más — agranda la terminal o filtra con --harness/--estado/--agent`); cabecera y resumen del `status` one-shot con TTY pasan por el MISMO recorte al ancho que la tabla (req 2); tests nuevos del recorte one-shot y de la celda compuesta CON color; `tableCell` (código muerto preexistente) eliminado | §7 |

### Changelog v1.6 → v1.7 (Encargo 7: identidad estable — una sesión, una fila)
| # | Cambio | Sección |
|---|---|---|
| I1 | **Contrato de identidad v1** (`meta.identity_version = 1`): `agent_id = '<harness>:<id-nativo>'` — SOLO datos estables del harness. La `fuente-segura` (hash de ruta, C4) DEJA de ser parte de la identidad (sigue viva como dato para cursors/privacidad). NUNCA derivar del: ruta (barras/mayúsculas/8.3), versión del harness ni hash de proyecto — la variación de ruta de Windows producía agent_id distintos para la MISMA sesión nativa (duplicados) | §5 |
| I2 | Unicidad: la PK de `agents.agent_id` ES la restricción UNIQUE sobre la composición nueva — la misma sesión nativa produce UN solo agent_id y el upsert la fusiona (una fila) en vez de insertar una segunda | §5 |
| I3 | id-nativo por harness: opencode = `ses_…` (global en la BD única del usuario — sin colisión cross-fuente); claude-code: raíz = session-uuid (UUIDv4, global en la práctica), subagente = `<session-uuid>/<agentId>` — agentId NO es único entre sesiones y el uuid del padre sale del LAYOUT H2 (`<session-uuid>/subagents/…`, el mismo uuid que verifica el enlace spawn del padre): identificador NATIVO de sesión, jamás una ruta de máquina (sin separadores/mayúsculas variables). El `sessionId` de las líneas del subagente NO entra en la identidad (puede no coincidir tras copias/resumes) | §2.1, §5 |
| I4 | Migración 1.3 → 1.4 (también desde buffers 1.2): re-key de las filas legacy `harness:<fuente-segura>:<nativo>` a la composición nueva; los duplicados (misma sesión nativa bajo fuentes distintas) se FUSIONAN conservando `first_seen` más antiguo y `last_seen` más reciente; muestras, rollup (buckets sumados), agent_locations y payloads de sync_outbox se RE-ATRIBUYEN sin pérdida; `parent_agent_id` reescrito; contador de filas fusionadas en `meta.identity_migrated` | §5 |
| I5 | Normalización de rutas para uso como CLAVE de cualquier tipo (`winpath.Normalize`): separadores `/`, mayúsculas y formas cortas 8.3 de Windows se canonicalizan ANTES de hashear (cursors.fuente; compone la fuente-segura). El upsert de `agent_locations` (PK = agent_id) ya no puede crear filas distintas por variación de ruta — la ruta dejó de estar en la clave | §5, §6.2 |
| I6 | **Regla de identidad:** cualquier cambio FUTURO de la composición del `agent_id` exige migración + bump de `schema_version` + bump de `identity_version` — el buffer jamás mezcla dos composiciones, y un cambio sin migración está PROHIBIDO | §5 |

### Changelog v1.5 → v1.6 (punto 3: ubicación del agente y nombre legible)
| # | Cambio | Sección |
|---|---|---|
| L1 | Tabla nueva **`agent_locations`** (agent_id, working_directory, host, display_name, updated_at): LOCAL-ONLY — jamás en samples, attrs, sync_outbox, cursors, export por defecto ni logs; NO viaja en el push futuro (si la central la quisiera: decisión posterior con path_policy). Migración ligera 1.2 → 1.3 (solo añade la tabla) | §5 |
| L2 | Origen de la ruta: opencode = `session_v2.directory` (forward-slashes, O1); claude-code = campo `cwd` del JSONL (H3, ya extraído como insumo del hash — sin cambios en parsers). JAMÁS se reconstruye desde un slug (R5/H4). Sin dato → `(desconocida)` | §2.1, §2.2, §5 |
| L3 | **Título de sesión DESCARTADO como insumo del nombre legible**: verificación empírica en la BD real del host (84/84 `session_v2.title` poblados, NINGUNO coincide con el primer prompt) + código fuente de opencode (`SessionTitle.Service` / `generateTitle(content)`) → el título lo genera un LLM a partir del CONTENIDO = contenido derivado del prompt, NO metadato puro del usuario. El nombre legible es `<carpeta-del-proyecto> <id-corto-de-sesión>` (p. ej. `mi-proyecto b3f5F`) | §5, §7 |
| L4 | `status`: la columna críptica RAÍZ-hash se REEMPLAZA por **UBICACIÓN** (ruta con `~` para el home) y AGENTE muestra el nombre legible (fallback: id nativo sin `agent_locations`); tabla local puede mostrar la ruta en claro (es el disco del usuario). `--json` NO lleva `working_directory` salvo con **`--with-paths`** (compartible por defecto; `display_name` — basename + id corto — viaja siempre). **Decisión del propietario ratificada 2026-12-06:** `display_name` (carpeta + id corto) SÍ viaja en el `--json` por defecto — útil para scripts; el basename puede codificar contexto sensible (p. ej. 'cliente-acme') — documentado como sensible; el opt-in único `--with-paths` solo rige `working_directory`; en `export`, `path_policy=hash` (default) omite AMBOS | §7 |
| L5 | **`paths.path_policy` = `hash` / `basename` / `clear`** en config (default `hash`): SOLO rige `export` y el push futuro, NUNCA `status` local ni `agent_locations`. `hash` = como hoy (sin rutas); `basename` = solo la carpeta; `clear` = ruta completa (con advertencia de privacidad) | §6.2, §7 |
| L6 | Canario ampliado: `agent_locations` entra en el barrido de SECRETOS (§9.2) y se siembra la ruta como EXCEPCIÓN SANCIONADA — el canario verifica los DOS lados: secretos jamás en la tabla, ruta jamás fuera de ella | §9.2 |

### Changelog v1.4 → v1.5 (decisiones del propietario sobre el análisis opencode)
| # | Cambio | Sección |
|---|---|---|
| D1 | `~/.local/share/opencode` en los TRES sistemas respetando `XDG_DATA_HOME`; `%LOCALAPPDATA%\opencode` = ruta SECUNDARIA solo para detectar "instalado sin datos" | §2.2, §3.3 |
| D2 | `sqlite_table_scan` = fuente primaria; `json_dir_scan` = estrategia de COMPATIBILIDAD, desactivada si no existen directorios JSON | §2.2, §3.1, §3.3 |
| D3 | "Instalado" = existencia de DATOS (no PATH ni binario); el muestreo de procesos incluye la app de escritorio | §2.2 |
| D4 | `confidence: measured` para opencode; `cost = 0.0` se guarda como 0 REAL (dato válido), no como "sin dato" | §2.2, §3.3 |
| D5/C5 | Estados E1 específicos opencode (OK / WARNING / CRITICAL con motivo propio `agent_turn_failed` / UNKNOWN) | §1.5, §2.2 |
| D6 | Subagentes vía `parent_id` resueltos en el modelo (`agents.parent_agent_id`) | §5, §7 |
| D7 | Introspección con `PRAGMA table_info` en runtime; criterio de versión REEMPLAZADO por capacidades del esquema | §3.1, §2.2 |
| C1 | Columnas con alternativas (listas ordenadas) + plan de lectura; `versions` pierde sentido → hash del schema; aplicado también a claude-code | §3.1, §3.3 |
| C2 | Extracción DENTRO de SQLite (`json_extract` en la propia SQL; contenido jamás en memoria); [A VERIFICAR] JSON1 en modernc + plan B | §3.1, §3.3, R16 |
| C3 | Deny-list dura + regla de carga rechazante; canario ampliado (`credential.value`, `service.json` password) | §3.1, §9.2 |
| C4 | Solo tablas v2 (congeladas PROHIBIDAS); test de regresión de no-duplicación | §2.2, §3.1, §9.2 |
| X1 | Puerto solo desde cmdline o tablas del sistema leídas SIN conectar (netstat sí, conectar no — alineación S11) | §2.2, R15 |
| X2 | "Agentes" en `status` = sesiones RAÍZ; hijos anidados bajo su padre (`--all`); el modelo conserva la relación | §5, §7 |
| G1 | Las reglas de lectura quedan como TESTS de la estrategia | §9.3, §3.1 |
| G2 | Fixture `-wal` SIN `-shm` (harness cerrado) + pre-check FAIL-CLOSED (hallazgo verificado en el host: modernc en mode=ro SÍ abre y CREA el `-shm` — recuperación wal-index; re-verificación por plataforma en CI [A VERIFICAR]) | §9.1, §3.1, R10 |
### Changelog v1.3 → v1.4 (análisis empírico REAL de opencode en el host)
| # | Cambio | Sección |
|---|---|---|
| O1 | Ruta del data dir: XDG POSIX incluso en Windows, resuelto sobre `%USERPROFILE%` (`~/.local/share/opencode` — VERIFICADO); `%LOCALAPPDATA%` DESCARTADO como data dir; CLI embebida en `%APPDATA%\ai.opencode.desktop\cli\<version>` (no en PATH); puerto de `serve` DINÁMICO (por PID→netstat, nunca asumir 4096) | §2.2, §2.4, §3.3, R15 |
| O2 | Fuente viva = SQLite único (migración JSON→SQLite COMPLETA; `storage/` = detrito); contenido real del data dir (db 78 MB WAL, -wal 17 MB activo, log/, snapshot/, shell/, bin/); `json_dir_scan` queda LEGACY pre-1.2 fuera del hito | §2.2, §3.3 |
| O3 | Doble mundo v1/v2: `session`/`message`/`part` congeladas al migrar, vivas `session_v2`/`session_message`/`session_part`; NO unir (ids `ses_` duplicados); leer SOLO v2 | §2.2, §3.3, R14 |
| O4 | Introspección de schema en runtime (`PRAGMA table_info`; 4 sistemas de marcado de migración: `migration` 65 ids, `__drizzle_migrations` 6, `kv.migration.v1-v2`, `storage/migration`); jamás DDL fijo ni `SELECT *` (proyección explícita) | §3.1, §9.2 |
| O5 | Shape real (`session_v2`/`session_message`/`session_part`/`project`) y manifiesto opencode REAL con allow/deny quirúrgicos (deny: secretos, contenido, kv, tablas v1, event/event_sequence, blobs) | §2.2, §3.3, §9.2 |
| O6 | Estado derivado: vida histórica (time_busy+idle+idle_outcome), en ejecución AHORA (part tool running / job running / idle outcome), sesión viva por proceso + mtime del `-wal` como latido; subagentes por `parent_id` | §2.2 |
| O7 | BD viva en WAL: acceso a `-wal`/`-shm` obligatorio (solo `.db` pierde el WAL — confirmado: 17 MB activos); `-wal` huérfanos = datos atrás en el tiempo; NUNCA checkpoint forzado; `time_*` en epoch-ms | §3.1, R10 |
| — | Regla de tokens: columnas de `session_v2` = PRIMARY (ya agregadas por sesión); `session_message` solo serie temporal por mensaje (NO doble-contar) | §2.2, §3.3, R14 |
### Changelog v1.2 → v1.3 (hallazgos empírico/documentales de claude-code + reordenación del plan)
| # | Cambio | Sección |
|---|---|---|
| ORD | Reordenación del plan: opencode PRIMER parser (sesiones reales en el host Windows: `~/.local/share/opencode`); claude-code segundo con fixtures documentales marcados `schema_unverified` hasta captura real (el host NO tiene claude-code instalado) | §12, §9.1, §9.3, §2 (intro) |
| H1 | Deduplicación de `usage` por `message.id` (un turno API = N líneas `assistant` con el MISMO usage; sumar naive multiplica por nº de bloques — error de orden de magnitud): `params.dedup_key` | §2.1, §3.1, §3.3, §9.1 |
| H2 | Subagentes reubicados: `<session-uuid>/subagents/agent-<agentId>.jsonl` (`isSidechain: true`); enlace por `toolUseResult.agentId` (no `sourceToolAssistantUUID`); subtrabajo = existencia/crecimiento del subdirectorio; fuente adicional en el manifiesto | §2.1, §3.3 |
| H3 | Rutas de campos reales: `message.model`, `message.usage` (input/output/cache_read/cache_creation); `cost`/`duration` NO existen → `cost_source: none`; `allow` candidata documental | §2.1, §3.3 |
| H4 | Slug de proyecto con PÉRDIDA TOTAL (todo no-alfanumérico → `-`, truncate 200 + hash base-36; colisionable): `project_hash` desde `cwd`, nunca desde el slug; cursor/`agent_id` por archivo | §2.1, §3.3, §6.2, R5 |
| H5 | Sin registro terminal de sesión; resume REABRE el mismo archivo; "terminado" = mtime; doble semántica `type: user`; tipos bookkeeping conocidos-pero-descartados | §2.1, §3.1 |
| H6 | Robustez del parser JSONL: streaming por offset (líneas de cientos de KB/MB), BOM/CRLF, última línea truncada, non-transcripts filtrados, subagentes ausentes = dato | §3.1, §9.1, R13 |
### Changelog v1.1 → v1.2 (revisión adversarial del propietario)
| # | Cambio | Sección |
|---|---|---|
| C1 | Estado obsoleto: `status` comprueba edad de la última muestra y lock/liveness del daemon → UNKNOWN con motivos nuevos `daemon_not_running` y `stale` | §1.5, §7 |
| C2 | Lock del daemon a nivel de SO (lockfile con PID, `flock`/`LockFileEx`); PROHIBIDO bloquear el SQLite | §1.4, §5, §7, R4 |
| C3 | FSEvents eliminado (requiere cgo); kqueue abre descriptor por archivo; hot set + RLIMIT_NOFILE; verificación obligatoria en runner macOS | §1.1, §2.5 (nuevo), §2.4, §9.3, R3/R11 |
| C4 | `cursors.fuente` y `agent_id` sin rutas en claro (ruta relativa con slug hasheado); canario barre `cursors` y `agent_id` | §5, §6.2, §9.2 |
| C5 | Tabla `samples_rollup` (agregado horario) antes de podar el crudo a 7 días | §5, §6.1 |
| A1 | `version_unverified` → decisión por hash de schema observado (motivo `schema_unverified`) | §1.5, §2.3, §3.3, §9.1 |
| A2 | CRITICAL a dos niveles: por-harness (garantizado) / por-sesión (best-effort, condicionado a `cwd`) | §1.5, §2.0, R12 |
| A3 | "Agente" en `status` = sesiones activas dentro de ventana configurable; histórico → `export` | §7 |
| A4 | Criterio de éxito con dos caminos: caliente (<1 s) y frío (objetivo separado) | §13 |
| D1 | Jamás registrar líneas crudas del transcript en errores del parser; caso canario específico | §6.2, §9.2 |
| D2 | Lectura WAL de BD ajena requiere `-wal`/`-shm`; `immutable=1` prohibido en BD vivas; fixtures con -wal/-shm reales | §3.1, §9.1 |
### Changelog v0.1 → v1.1 (ajustes del propietario)

| # | Ajuste aplicado | Sección |
|---|---|---|
| 1 | Cuarto estado UNKNOWN; contrato de estados OK / WARNING / CRITICAL / UNKNOWN | §1.5 (nuevo), §5 (`samples.estado`) |
| 2 | `confidence` (`measured` \| `estimated`) en cada muestra | §5 (`samples`) |
| 3 | Rutas y slugs de proyecto hasheados con clave local (`hash: [project_slug]`; id de clave en `meta`) | §3.1, §3.3, §5 (`meta`, `agents`), §6.2, R8 |
| 4 | `sqlite_table_scan` sobre SQLite ajeno: solo lectura, `busy_timeout`, sin checkpoints ni escrituras; WAL = lectura concurrente sin bloquear | §3.1, R10 |
| 5 | El watcher vigila directorios, no archivos individuales (unidad estable) | §1.2, §2.0, §3.1 |
| 6 | Daemon por usuario como servicio headless; Linux/macOS objetivos principales; CI SIEMPRE las 3 plataformas | §1.4, §9.3, §10.3 |
| 7 | Tabla `commands` reservada y vacía (canal de control futuro) | §5 |
| 8 | `host_id` y `schema_version` en `meta` (sync futuro) | §5 |
| 9 | Prueba canario de privacidad + `TestResourceBudget` con márgenes relativos contra línea base del mismo runner | §9.2, §9.4, R9 |
| — | Esquema consolidado, manifiesto consolidado (con ejemplo claude-code literal), diagrama consolidado, Plan de construcción, Criterio de éxito | §5, §3.1/§3.3, §1.2, §12 (nuevo), §13 (nuevo) |

---
## 1. Visión general

### 1.1 Principios

1. **Observador puro:** Scout nunca escribe dentro del árbol de datos de un harness, nunca intercepta tráfico, nunca exige permisos elevados. Toda su escritura ocurre en su propio directorio (`%LOCALAPPDATA%\scout` en Windows, `~/.local/share/scout` en Linux, `~/Library/Application Support/scout` en macOS — **[A VERIFICAR]** rutas de datos por convención de cada OS en la implementación).
2. **Eventos primero:** el sistema reacciona a eventos del sistema de archivos (ReadDirectoryChangesW / inotify / kqueue) y a un muestreo lento del árbol de procesos local. La reconciliación periódica existe solo como red de seguridad de baja frecuencia, no como mecanismo primario. **Cero escaneo de red** (prohibición S11 de ARCHITECTURE-FLEET: nunca escaneo activo de puertos; Scout no abre ni sondea sockets).
3. **Contenido fuera por defecto:** los extractores solo emiten campos de una allowlist (métricas: modelo, tokens, costo, estado, duración, conteo de tool calls). El contenido de transcripciones (texto de mensajes, argumentos de tools, salidas de comandos) se descarta **en la etapa `redact`** (punto marcado en el diagrama v1.1): nunca entra en memoria más allá de la línea/fila que se está parseando, nunca llega al buffer.
4. **Cero superficie de red:** ni el daemon ni la CLI escuchan en ningún puerto — **sin red, ni siquiera loopback**. La CLI consume el buffer SQLite directamente (modo WAL). Esto alinea Scout con la filosofía S7 de ARCHITECTURE-FLEET (bind localhost, nada expuesto) y hace trivial el modo one-shot.
5. **Recursos medibles:** presupuesto objetivo: RSS en el orden de decenas de MB (< 50 MB pico) y CPU casi nula en reposo (< 1 % de un núcleo medido en ventana de reposo; < 3 % promedio bajo tormenta de eventos — red de seguridad absoluta, el blanco de eficiencia se vigila con el margen relativo). Convertido en test automático con márgenes relativos contra línea base del mismo runner, por OS en CI (§9.4).
6. **Degradación elegante ante cambios de formato (v1.17):** cada harness evoluciona su esquema; el estado lo decide la **verificación mecánica** — si los campos críticos están presentes y la lectura es sana, el estado es REAL (derivado del dato), y un formato NO certificado (hash desconocido) es **información de auditoría** (§9.5), no un gate de estado. Solo cuando la lectura está rota de verdad (columna crítica faltante, errores de parseo / líneas no reconocidas sobre umbral, fuente ilegible) el extractor **no inventa datos: reporta estado UNKNOWN** (§1.5) y sigue operando con lo que sí entiende (§9.5). Racional del owner: el usuario instala y ve el estado real de sus recursos; una actualización de formato de un harness no debe convertir el producto en un muro de UNKNOWNs inaccionables.
7. **Camino abierto a la central:** todo lo persistido lleva las claves de sincronización futura (`sync_seq`, outbox, `host_id`, `schema_version` en `meta`), sin implementar el push en este hito.

### 1.2 Diagrama consolidado

```
   Máquina (host del usuario) · scout: daemon POR USUARIO, binario único
   ─────────────────────────── sin red, ni siquiera loopback ───────────────────────────

   fuentes locales (solo lectura)                 ┌ el usuario del host ┐
   ┌──────────────────────────────┐               │                     │
   │ directorios de sesión de los │               │  daemon por usuario │
   │ harnesses (JSONL/SQLite/JSON)│──────────────▶│  (binario único,    │
   │ procesos del usuario         │──┐            │  headless)          │
   └──────────────────────────────┘  │            │                     │
                                     │            │  discovery          │
                                     └───────────▶│  (manifiestos)      │
                                                  │      │              │
   gopsutil (muestreo lento) ────────────────────▶│      ▼              │
                                                  │  watcher            │
                                                  │  (fsnotify por      │
                                                  │   DIRECTORIO)       │
                                                  │      │              │
                                                  │      ▼              │
                                                  │  harness/parse      │
                                                  │  (3 estrategias     │
                                                  │   declarativas)     │
                                                  │      │              │
                                                  │      ▼              │
                                                  │  redact             │
                                                  │  (allowlist + hash  │
                                                  │   local: descarta   │
                                                  │   contenido AQUÍ)   │
                                                  │      │              │
                                                  │      ▼              │
                                                  │  aggregate          │
                                                  │  (samples con       │
                                                  │   estado+confidence)│
                                                  │      │              │
                                                  │      ▼              │
                                                  │  store              │
                                                  │  buffer SQLite WAL  │
                                                  │  (ÚNICO escritor)   │
                                                  │      ▲              │
                                                  │──────┼──────────────┘
                                                  │  lectura directa readonly
                                                  │  CLI: status · doctor · export
                                                  └─────────────────────
```

Flujo de datos alto nivel:

1. `watcher` vigila **directorios** (nunca archivos individuales: los transcripts rotan y cambian de nombre; el directorio es la unidad estable). Un archivo nuevo/modificado dentro del directorio vigilado dispara el pipeline.
2. `discovery` resuelve: qué harness, qué agente/sesión nativa, qué fuente (JSONL / SQLite / JSON dir), y compara contra `cursors` (cursor por fuente).
3. `harness/parse` parsea **solo el delta** (offset nuevo del archivo, filas nuevas de la tabla) y emite el modelo común tipado en Go.
4. `redact` aplica la allowlist y el hash local: todo campo no declarado se descarta; las rutas y slugs de proyecto se convierten a `project_hash`; el contenido se descarta **aquí** y nunca avanza.
5. `aggregate` produce **muestras** (`samples`) con estado (OK/WARNING/CRITICAL/UNKNOWN, §1.5) y `confidence`; `store` las persiste junto a `agents`, `cursors`, `commands` (reservada) y `sync_outbox`.
6. La CLI lee el buffer (readonly) para `status`/`doctor`/`export`; `doctor` además ejecuta chequeos activos de entorno.
### 1.3 Decisiones clave (resumen; ADRs completos en §10)

| # | Decisión | Alternativa descartada | Por qué |
|---|---|---|---|
| D1 | Binario único estático, `CGO_ENABLED=0`, SQLite con **`modernc.org/sqlite`** (driver puro-Go, traducción de sqlite3 amalgamation a Go) | `mattn/go-sqlite3` (cgo); `bbolt` (KV puro-Go) | cgo rompe el cross-compile trivial de la matriz de 5+ targets y complica el binario estático por OS; bbolt no da SQL/agregaciones ni WAL concurrente lector-escritor que el contrato CLI-buffer exige. El driver puro-Go es más lento (~2x en writes) pero la carga es de decenas de writes/min, irrelevante. Dependencia grande (compila lento) mitigada con cache de build. |
| D2 | Eventos FS con **`fsnotify`** + reconciliación lenta configurable (default 60 s, puede desactivarse) | (a) watchers nativos a mano (RDCW/inotify/kqueue), (b) polling puro | (a) triplica el mantenimiento por OS y reintroduce riesgo de errores de handle en Windows; (b) viola el principio orientado a eventos y encarece CPU/batería. fsnotify cubre los 3 OS con una sola API; en macOS usa kqueue por-directorio (ver §2.5 y riesgo R3: hot set + límites de descriptores) y la reconciliación lenta compensa huecos. La reconciliación no es "sondeo": es barrido de verificación de cursor, barato y desactivable. |
| D3 | Muestreo de procesos con **`gopsutil/v4`** (puro-Go) a intervalo lento (default 15 s) | netlink proc-connector (solo Linux), ETW/WTSS en Windows, enumeración a mano | gopsutil abstrae /proc, sysctl (macOS) y Toolhelp32 (Windows) con licencia MIT y sin cgo. Los conectores de eventos de proceso no existen de forma uniforme en los 3 OS; un sampler a 15 s es costo de CPU despreciable y suficiente para corroborar liveness. |
| D4 | **Liveness primaria por actividad de sesión en disco** (mtime + delta de cursor del transcript), procesos como corroboración | solo procesos; solo lockfiles | los binarios de harness son procesos genéricos `node`/`python`/`opencode` cuyo nombre y firma cambian entre versiones y OS; el transcript que crece es la señal más fiable y version-independiente. Un lockfile es writing-into-third-party-expectations frágil y no está documentado en ningún harness. |
| D5 | La CLI **lee el buffer SQLite directamente** (modo WAL, conexión readonly) | localhost TCP/gRPC; named pipe; API REST local | superficie de red cero — sin red ni siquiera loopback (principio 4) —, sin ciclo de vida de socket ni seguridad de IPC que diseñar; WAL permite un escritor (daemon) + lectores (CLI) concurrentes sin bloqueo perceptible. Si en el futuro la UI web embebida o la central exigen un servidor local, se añade **encima** del mismo buffer sin cambiar el contrato. |
| D6 | Adaptadores **declarativos**: manifiestos YAML embebidos (`go:embed`) con estrategias de parser builtin parametrizables + overrides en disco | (a) todo hardcodeado por harness; (b) scripting embebido (Lua/JS) en adapters | (a) hace el cambio de formato de un harness un cambio de código; (b) rompe el binario estático puro-Go o introduce un runtime interpretado (superficie de riesgo). El 80 % de la variabilidad entre harness/OS/versión es *datos* (rutas, globs, mapeos de campos), no lógica. |
| D7 | CLI con **`cobra`** | stdlib `flag` | subcomandos, help generado, flags persistentes y `--json` transversal salen gratis; dependencia madura y ubicua. |
| D8 | Configuración en **TOML** (`BurntSushi/toml`) en `~/.config/scout/config.toml` (+ overrides por flags) | YAML de usuario | el usuario edita config a mano; TOML es menos propenso a errores de indentación. Los manifiestos (que sí son YAML, embebidos) son artefactos de ingeniería, no de usuario. |
| D9 | El watcher vigila **directorios**, no archivos individuales | vigilar archivos por nombre | los transcripts rotan y cambian de nombre (nuevo uuid por sesión, truncados, renames al finalizar); el directorio es la unidad estable que sobrevive a las rotaciones. El cursor de extracción sigue siendo por fuente (offset/rowid), pero la vigilancia es por directorio (§2.0). |
| D10 | Rutas y slugs de proyecto se **hashean con clave local** antes de persistir (`hash: [project_slug]` en manifiesto) | guardar la ruta en claro | la ruta del proyecto puede filtrar nombres de usuario, clientes o repos privados; el hash con clave local (§6.2) mantiene la correlabilidad local (mismo proyecto → mismo hash) sin exponerla. |

### 1.4 Modos de operación

- **Residente (`scout watch`):** daemon **por usuario**, sin interfaz gráfica (headless), pensado para correr **como servicio del usuario, no del sistema**: unidad `systemd --user` en Linux y **LaunchAgent** en macOS son los objetivos principales de integración; en Windows, **tarea programada por usuario** o ejecución manual — nunca un servicio del sistema que pida elevación. Posee un **lock a nivel de SO** sobre el archivo `<datadir>/daemon.lock` con PID, fecha y hora de creación del proceso (`ct=<ms>`) dentro (`flock` en POSIX, `LockFileEx` en Windows); **jamás bloquea el SQLite** (C2). Detecta harnesses, sigue agentes, agrega, compacta. **Supervisión (v1.9, Encargo 6):** el arranque automático que `install` configura lleva REINICIO AUTOMÁTICO al fallar — Windows: repaso de repetición del trigger (1 min, indefinido; el que relanza al daemon muerto — `RestartOnFailure` no dispara con exit codes: medido) + RestartOnFailure 3×1m (fallos de arranque) + sin tope de 72 h; Linux: `Restart=on-failure` + `RestartSec` [A VERIFICAR por CI]; macOS: `KeepAlive={SuccessfulExit=false}` [A VERIFICAR por CI]. `scout service status` lo consulta (no lo instala).
- **Objetivos principales: Linux y macOS** para el daemon y la CI: ahí se prioriza la optimización de las rutas del FS (inotify/kqueue) y la integración de servicio (`systemd --user` / LaunchAgent). **Windows queda como entorno de desarrollo interactivo verificado.** La matriz de CI testea SIEMPRE las tres plataformas (§9.3): "objetivos principales" define dónde va el esfuerzo de optimización e integración, no qué plataformas se prueban.
- **One-shot:** (a) `status`/`doctor`/`export` leen el buffer existente sin daemon; si nunca hubo daemon, `status` ejecuta un barrido único en-proceso (mismo pipeline, `--once`) para no devolver vacío engañoso. (b) `watch --once` ejecuta exactamente un ciclo de descubrimiento+extracción y sale (útil para CI y para el test de presupuesto).
- **Coexistencia:** un solo daemon **por usuario**. Un segundo `watch` del mismo usuario falla con mensaje claro y sugiere `status`.
- **Lock del daemon (v1.2, C2; v1.9 Encargo 6):** lock a nivel de SO (`flock` POSIX / `LockFileEx` Windows) sobre `<datadir>/daemon.lock` con PID + fecha + `create_time` del poseedor dentro; **PROHIBIDO bloquear el SQLite**: en WAL un lock exclusivo impediría las lecturas concurrentes de la CLI (viola D5), y el kernel libera el lock al morir el proceso (crash-safe, sin huérfanos — un `watch` nuevo RECLAMA un lock huérfano sin intervención: `acquireLock` solo falla con poseedor vivo). El PID + create_time permiten a `status` distinguir `daemon_not_running` (PID muerto, lock huérfano o PID reutilizado por otro programa — la hora de creación del proceso es el árbitro) de `stale` (lock vivo pero muestra vieja); un PID vivo que NO es Scout (identidad por nombre/exe + create_time) JAMÁS se trata como daemon activo ni se reclama (error claro), y `uninstall` jamás lo señaliza. Una fila de respaldo en `meta` (`daemon_pid` + latido) es consultable sin lock.

### 1.5 Contrato de estados del agente (v1.2)

Cada muestra (`samples.estado`) lleva uno de cuatro estados. Es el contrato visible en `status` y `doctor`:

| Estado | Cuándo aplica |
|---|---|
| **OK** | El transcript/fuente crece (actividad reciente), **o** hay procesos vivos del harness en reposo legítimo (corroboración por harness, A2) (sin actividad esperada: el agente terminó su turno y el harness sigue abierto, o es un residente idle). |
| **WARNING** | Sin crecimiento de la fuente de forma prolongada (umbral configurable) **con** procesos vivos del harness (corroboración por harness; posible turno atascado/bloqueo), **o** consumo sobre umbral (tokens/costo por ventana por encima del tope configurado). |
| **CRITICAL** | Dos niveles (v1.2, A2). *Por-harness (garantizado):* ningún proceso vivo del harness y alguna fuente con actividad reciente de turno (el harness murió con trabajo en curso). *Por-sesión (best-effort):* el proceso enlazado a ESA sesión (vía `cwd`, cuando está disponible) murió con turno en curso. *O* presupuesto agotado (tope de tokens/costo del periodo consumido). |
| **UNKNOWN** | (v1.17: reservado para cuando el dato sería mentira) rotura de formato conocida (`schema_drift`: columna crítica faltante o tasa de líneas no reconocidas sobre umbral), la fuente es ilegible (permisos, BD corrupta/lock permanente, archivo truncado) (`source_unreadable`), el daemon está caído (`daemon_not_running`) o la última muestra es vieja (`stale`) — los dos últimos se evalúan EN LECTURA (C1). Un shape **NO certificado** (hash sin fixture, la antigua `schema_unverified`) YA NO es un estado: con lectura sana se deriva el estado real y la certificación es información de auditoría (`schema_observations` + `doctor`, v1.17). Las muestras persistidas por scouts anteriores pueden traer `schema_unverified` aún (compatibilidad — el re-muestreo lo sustituye). |

Reglas del contrato:
- **UNKNOWN es honestidad, no error:** un estado UNKNOWN nunca se degrada a OK por silencio; `status`/`doctor` lo muestran con su motivo (`status_reason`: `schema_drift` | `source_unreadable` | `daemon_not_running` | `stale`; v1.17: `schema_unverified` ya NO se emite como estado — permanece en el contrato solo para muestras persistidas por scouts anteriores). La tabla `status` muestra los motivos en TEXTO HUMANO (`humanReasons`, `status_layout.go`); el contrato exacto y `--json` no cambian.
- **El estado no quedó congelado con la muestra (v1.2, C1):** el estado se calcula al escribir la muestra, pero `status`/`doctor` lo re-evalúan en LECTURA: (a) edad de la última muestra vs `stale_after` (config) → UNKNOWN con motivo `stale`; (b) lock/liveness del daemon (archivo de lock con PID, C2) → UNKNOWN con motivo `daemon_not_running`. Sin daemon vivo NINGUNA lectura muestra OK eterno. Las filas de `samples` conservan el estado original (la historia no se reescribe); la re-evaluación es de presentación.
- **Motivos específicos por harness (v1.5, E1/D5):** los 5 motivos globales (`schema_unverified` | `schema_drift` | `source_unreadable` | `daemon_not_running` | `stale`) describen por qué una LECTURA no es confiable. Un harness puede aportar motivos PROPIOS con base medida en su propia BD: opencode define **`agent_turn_failed`** (CRITICAL por `idle_outcome = failed` en un turno reciente — fallo del AGENTE, no del observador; NO depende del vínculo proceso↔sesión de R12: mejora real frente a claude-code). Conviven: un motivo global anula la confianza de la muestra; uno específico describe el estado del agente con datos del harness.
- La razón (por qué ese estado) viaja siempre junto al estado; el estado sin motivo no es una muestra válida.
- `confidence` acompaña a cada muestra (§5): `measured` (valores leídos directamente de la fuente) o `estimated` (derivados: p. ej. tokens reconstruidos por diferencia de acumulados, costo estimado por pricing, liveness inferida por reconciliación en lugar de evento observado).
- **Asociación proceso↔sesión (v1.2, A2):** los procesos de los harnesses son `node`/`python` genéricos: (a) la corroboración a nivel de HARNESS ("¿hay algún proceso vivo de este harness?") está garantizada; (b) la asociación por SESIÓN es best-effort y SOLO cuando el `cwd` del proceso permite enlazarla — el `cwd` puede no estar disponible (permisos/OS); (c) `doctor` reporta explícitamente cuándo la asociación por sesión no está disponible y qué se pierde: el CRITICAL por sesión degrada a corroboración por harness (nunca se emite un CRITICAL por sesión sin enlace verificado; si se emite, es `confidence: measured`).
- Un WARNING/CRITICAL persistente queda reflejado en `sync_outbox` (para que la central futura lo vea como `fleet_events`).
---

## 2. Matriz de descubrimiento: harness × OS

> Prioridad de implementación (Plan de construcción, §12; v1.3 ORD, actualizado v1.19): **opencode → claude-code → antigravity → hermes** — el host de desarrollo Windows NO tiene claude-code instalado (sus fixtures serían documentales) pero SÍ tiene sesiones reales de opencode (`~/.local/share/opencode`) y de antigravity (`~/.gemini/antigravity`); antigravity entra ANTES que hermes (que queda especificado desde ya como placeholder).

### 2.0 Reglas transversales de resolución de rutas

- Expansión: `%USERPROFILE%` / `~` / `$HOME` / `%LOCALAPPDATA%` / `$XDG_DATA_HOME` se resuelven con las reglas del OS; `XDG_DATA_HOME` respetado en Linux/macOS cuando esté definido.
- Cada ruta del manifiesto declara `os: windows|darwin|linux` con fallback explícito; una ruta no resoluble **no es error**: genera `harness.not_installed` para ese OS y desaparece de `status` (visible en `doctor`).
- **El watcher vigila directorios, nunca archivos individuales** (D9): los transcripts rotan y cambian de nombre; el directorio es la unidad estable. Windows: RDCW es recursivo nativo por directorio; Linux/macOS: registro de cada subdirectorio con límite de profundidad y de watchers, con reconciliación de seguridad. El cursor de extracción (`cursors`) sigue siendo por fuente (archivo/offset o tabla/rowid), con inodo/file-id para sobrevivir a renombres.
- **Asociación proceso↔sesión (v1.2, A2):** corroboración a nivel de HARNESS garantizada ("¿hay algún proceso vivo de este harness?"); asociación por SESIÓN solo best-effort, cuando el `cwd` del proceso permite enlazarla (no disponible en todos los sistemas/permisos); `doctor` reporta cuándo la asociación por sesión no está disponible y qué se pierde (CRITICAL por sesión degrada a corroboración por harness).

### 2.1 claude-code (Anthropic)

| Aspecto | Detalle |
|---|---|
| **Detectar que corre** | (1) *Señal primaria:* actividad FS en `~/.claude/projects/<proyecto>/*.jsonl` (y `<session-uuid>/subagents/*.jsonl`, H2) con mtime < umbral `active_threshold` (default 90 s, configurable). (2) *Corroboración:* proceso cuyo nombre de ejecutable o línea de comando matchea `claude` (node wrapper; patrones **[A VERIFICAR]** contra instalación real: `claude`, `claude.exe`, `node .../claude`). Ambas señales se registran; `status` usa la FS como verdad. |
| **Rutas Windows** | Transcripts: `%USERPROFILE%\.claude\projects\<proyecto>\<session-uuid>.jsonl`. Config: `%USERPROFILE%\.claude\settings.json`. **[A VERIFICAR]** que no exista variante bajo `%LOCALAPPDATA%` según instalador/npm. |
| **Rutas macOS/Linux** | `~/.claude/projects/<proyecto>/*.jsonl` (idéntico). **[A VERIFICAR]** en macOS permisos TCC si el directorio del usuario está protegido (no debería para `~/.claude`, pero se verifica en CI mac). |
| **`<proyecto>` (slug) — v1.3, H4** | El slug sustituye TODO carácter no alfanumérico por `-` (y si excede 200 chars trunca + hash base-36): **IRREVERSIBLE** — un `-` del nombre es indistinguible de un separador y dos rutas distintas pueden colisionar en el mismo slug. NORMA: `project_hash` se computa desde el `cwd` de las líneas (nunca desde el slug); el cursor es por ARCHIVO (session-uuid), jamás por slug. **v1.7 (I1):** el `agent_id` TAMPOCO lleva ya la fuente — identidad = `claude-code:<session-uuid>` (raíz) y `claude-code:<session-uuid>/<agentId>` (subagente H2). |
| **Fuente (v1.3, H5)** | JSONL: un archivo por sesión; append-only. **Sin registro terminal:** no hay entrada de "resultado final"; el archivo simplemente deja de crecer, y al hacer resume se REABRE el mismo archivo (mismo session-uuid; el JSONL puede abarcar días) → "terminado" solo significa "hace > threshold que no crece" (mtime). Cursor = offset por archivo (session-uuid), jamás por slug (H4); el watcher vigila el directorio contenedor. |
| **Campos extraídos (allowlist) — v1.3, H3** | session_id (nombre de archivo, = `sessionId`), modelo en `message.model` (NO top-level), `usage` en `message.usage` con CUATRO contadores enteros: `input_tokens`, `output_tokens`, `cache_read_input_tokens`, `cache_creation_input_tokens` — con dedup por `message.id` (H1). **`cost`/`duration` NO existen en el transcript** → `cost_source: none` + cómputo local por tabla de precios si se quiere. Otros top-level reales: `type`, `uuid`, `parentUuid`, `timestamp` (ISO 8601 con ms y Z), `sessionId`, `cwd` (insumo del hash, jamás persistido en claro; v1.6: TAMBIÉN alimenta `agent_locations` — ruta en claro LOCAL-ONLY, §5), `gitBranch`, `version` (del CLI que escribió la línea — insumo de drift), `isSidechain`. Estado del contrato §1.5. `source: disk_scrape` (ARCHITECTURE-FLEET §2.3). |
| **Subagentes (v1.3, H2)** | Builds 2.1.x NO intercalan sidechains en el archivo principal: todas las líneas del principal llevan `isSidechain: false` y cada subagente vive en `<session-uuid>/subagents/agent-<agentId>.jsonl` (líneas con `isSidechain: true`; `agentId` = nombre de archivo). El enlace padre→subagente está en `toolUseResult.agentId` del tool_result de la llamada `Agent` (antes `Task`); **`sourceToolAssistantUUID` NO es el puntero de spawn**. Leer solo el principal subestima el trabajo silenciosamente → el manifiesto declara el subdirectorio `subagents/` como fuente adicional del mismo harness (el watcher por directorios ya lo cubre); subtrabajo = existencia/crecimiento del subdirectorio. |
| **Tipos de entrada (v1.3, H5)** | El set de tipos cambia entre versiones (≈15; ~10 son bookkeeping sin métricas: `summary`, `attachment`, `ai-title`, `custom-title`, `agent-name`, `permission-mode`, `file-history-snapshot`, …) → `params.entries` los lista como conocidos-pero-descartados para no inflar `unknown_lines`. Doble semántica de `type: user`: prompt humano (`message.content` string) vs tool_result (`message.content[0].type = tool_result` + `toolUseResult` top-level) — el fieldmap lo declara aunque solo se extraigan métricas. |
| **OTel** | Claude Code exporta `claude_code.token.usage` y `claude_code.cost.usage` vía OpenTelemetry. En hito 1 NO se consume (implica receptor de red). Queda registrado como fuente futura para la central. |
| **Riesgo de versión** | El schema por línea del JSONL cambia entre versiones (campos de usage, tipos de entry); el top-level `version` (del CLI que escribió la línea) es insumo directo de drift (H3). H1/H2/H3/H5 son dependientes de versión y se validan por fixtures; **H1 es crítico: sin dedup los tokens se multiplican por el nº de bloques de stream**. Mitigación: parser `jsonl_line_schema` tolerante (§3.1), fixtures por versión (§9.1), estado UNKNOWN con motivo `schema_drift` (§1.5, §9.5). |

### 2.2 opencode (Anomaly)

| Aspecto | Detalle |
|---|---|
| **Detectar que corre (v1.4, O1)** | (1) *Señal primaria:* actividad FS en `~/.local/share/opencode/opencode.db` y su `-wal` (mtime del WAL = mejor "latido": datos recientes pueden vivir SOLO en el WAL). (2) *Corroboración:* opencode en Windows NO está en PATH — la instalación viva es la desktop app con CLI embebida en `%APPDATA%\ai.opencode.desktop\cli\<version>\opencode-cli.exe` (patrones: `opencode-cli.exe`, `OpenCode.exe`, `opencode-pty.exe`, tolerantes a versión). El puerto de `serve` es DINÁMICO y solo es señal si sale de la LÍNEA DE COMANDOS del proceso (cmdline legible) o de tablas del SISTEMA leídas sin conectar — netstat SÍ (lee tablas del SO), conectarse al puerto NO (X1/S11); jamás asumir 4096 ni abrir una conexión para "descubrir" el puerto: si solo se puede saber conectando, queda fuera. La FS sigue siendo la verdad. **"Instalado" (D3) = existencia de DATOS** (`~/.local/share/opencode` con `opencode.db`), no PATH ni binario; el muestreo incluye la app de escritorio (`OpenCode.exe`). |
| **Rutas Windows — v1.4, O1 (VERIFICADO en el host)** | opencode usa paths estilo XDG POSIX **incluso en Windows**, resueltos sobre `%USERPROFILE%`: data dir real `~/.local/share/opencode` (= `%USERPROFILE%\.local\share\opencode`), cache `~/.cache/opencode`, config `~/.config/opencode`. **D1:** `~/.local/share/opencode` se resuelve en los TRES sistemas respetando `XDG_DATA_HOME`; `%LOCALAPPDATA%\opencode` queda como ruta SECUNDARIA solo para detectar "instalado sin datos" (contiene una instalación vieja de binarios sin datos). |
| **Rutas macOS/Linux (v1.4, O2)** | `~/.local/share/opencode/` (respeta `XDG_DATA_HOME`). Contenido real del data dir: `opencode.db` (78 MB, `journal_mode=wal`), `-wal` ACTIVO no checkpointeado (17 MB), `-shm`, `log/` (texto plano con `run=<id>`, no JSON), `snapshot/` (blobs git), `shell/` (.out por sesión), `bin/` (cache tooling). La migración JSON→SQLite está COMPLETA: `storage/` es solo detrito (marcador de migración "2", `session_diff` vacíos). |
| **Doble mundo v1/v2 (v1.4, O3)** | Las tablas `session`, `message`, `part` quedaron CONGELADAS al instante de la migración (timestamps idénticos); las vivas son `session_v2`, `session_message`, `session_part`. **NO unir v1+v2**: los ids `ses_` de v1 existen también como filas v2 migradas → duplicados. Regla del parser (C4): **leer SOLO `session_v2`, `session_message`, `session_part`**; las congeladas `session`, `message`, `part` quedan PROHIBIDAS — test de regresión de no-duplicación (§9.2). `json_dir_scan` queda como estrategia de COMPATIBILIDAD pre-1.2 (D2): desactivada si no existen directorios JSON de sesiones (en el host no existen); se conserva especificada como capacidad de la capa declarativa (§3.1). |
| **Shape real (v1.4, O5)** | `session_v2` (57 filas, tabla plana — vive casi todo): `id` (`ses_…`, 30 chars), `project_id` (FK 40-hex o `global`), `parent_id` (subagentes/child; 45/57 poblado), `directory` (FORWARD slashes incluso en Windows — no normalizar asumiendo `\`; v1.6: alimenta `agent_locations` — ruta en claro LOCAL-ONLY, §5), `title`, `version`, `agent`, `model`, `cost` (REAL DEFAULT 0 — agregado por sesión; **D4: `cost = 0.0` es DATO VÁLIDO (0 REAL, no "sin dato") y `confidence: measured` para opencode**; no asumir >0), `tokens_input/_output/_reasoning/_cache_read/_cache_write` (ya agregados por sesión), `time_*` en epoch MILISEGUNDOS, `idle_outcome` (`succeeded`\|`failed`), `time_archived` NO poblado aquí (no confiar en él para "terminada"). `session_message` (5801): `id` (`msg_…`), `session_id` FK, `type` (enum: assistant/user/idle/synthetic/system/agent-switched/model-switched/compaction), `seq`, `time_*` epoch-ms, `data` JSON (time{...}, model{providerID,id,variant} — modelo POR MENSAJE, content LISTA — jamás, tokens{input,output,reasoning,cache{read,write}} — sin total en v2, cost INT, finish/rawFinish, outcome solo en `idle`, snapshot) — parseo QUIRÚRGICO de claves declaradas, jamás el objeto completo. `session_part` (1191): PK (message_id, ordinal), `type` (tool/reasoning/text), `call_id`, data JSON tool `{id, name, executed, state.status}` — jamás `state.input/content/error/text`. `project`: id, worktree (forward-slashes), vcs (NULL\|git), time_*. **Deny OBLIGATORIO:** `credential.value`, `account.*_token`/secrets, `session_share.secret`, todo lo de contenido (`content`, `text`, `state.input/content/error`, `todo.content`), `kv` completo, tablas v1 congeladas, `event`/`event_sequence`, blobs. |
| **Estado derivado (v1.4, O6)** | El estado de sesión NO es un campo: se deriva de (a) vida histórica: `time_busy` + `time_idle`+`idle_outcome` (fin de turno observado) + `time_created`/`time_updated`; (b) en ejecución AHORA: part `tool` con `state.status='running'`, `job.status='running'` (kind subagent), `session_message.type='idle'` con `outcome` como fin de turno; (c) sesión viva por proceso: `opencode-cli.exe`/`OpenCode.exe`/`opencode-pty.exe` + puerto solo vía cmdline del proceso o netstat leído SIN conectar (X1/S11) + mtime del `-wal` como proxy de actividad de escritura. Subagentes: `parent_id` (v2; **D6:** resueltos en el modelo como `parent_agent_id`, §5). |
| **Estados E1 (v1.5, D5/C5 — específicos opencode, a validar con fixtures)** | **OK:** hay partes `running`, o el WAL/`time_idle` muestran actividad reciente, o la sesión terminó con `succeeded`. **WARNING:** partes `running` sin avance del WAL por más del umbral — NOTA (v1.5): el "avance del WAL" se mide por-SESIÓN usando `time_updated` de la sesión como PROXY (no el mtime global del archivo `-wal`: es por-sesión y evita acoplar el estado de una sesión al latido de otras). **CRITICAL:** `idle_outcome = failed` en un turno reciente — motivo PROPIO **`agent_turn_failed`** (fallo del AGENTE, no del proceso; base medida en la propia BD, NO depende del vínculo proceso↔sesión de R12: mejora real frente a claude-code — los estados específicos por harness se derivan de datos que el harness expone). **UNKNOWN:** esquema no reconocido o fuente ilegible. |
| **Riesgo de versión (v1.4, O4)** | El schema de opencode evoluciona con columnas añadidas inline y tiene CUATRO sistemas de marcado de migración (tabla `migration` con 65 ids, `__drizzle_migrations` con 6, `kv.migration.v1-v2`, archivo `storage/migration`) → el DDL es instable por diseño. Mitigación: introspección en runtime y REEMPLAZO del criterio de versión por CAPACIDADES del esquema (D7; §3.1 h/k), validación por presencia, fixtures reales del host (1.2.24→2.4.3), UNKNOWN por `schema_drift`/`schema_unverified`. |

### 2.3 hermes (Nous Research)

| Aspecto | Detalle |
|---|---|
| **Nota de prioridad** | Especificado completo aquí; la **construcción entra después de opencode y claude-code** (§12). |
| **Detectar que corre** | (1) *Señal primaria:* actividad FS en `~/.hermes` (state.db / WAL). (2) *Corroboración:* proceso `hermes` (python; incluye `hermes acp`). |
| **Rutas Windows** | `%USERPROFILE%\.hermes\state.db` **[A VERIFICAR]** — hermes es Python; asume convención `~/.hermes`, no confirmado en Windows. |
| **Rutas macOS/Linux** | `~/.hermes/state.db` (SQLite; sesiones listables/reanudables — RESEARCH §2.6), `~/.hermes/config.yaml`, `~/.hermes/.env`. |
| **Activity log** | El activity log vivo de ACP son frames efímeros (no persistentes) → en hito 1 la única fuente es `state.db` (`disk_scrape`). |
| **Campos extraídos (allowlist)** | session_id, timestamps, modelo/proveedor si state.db los persiste, tokens/costo si están en la DB, `project_hash`, estado del contrato §1.5. El schema de tablas de state.db **[A VERIFICAR]** contra instalación real: el manifiesto inicial lleva los mapeos marcados `verify: pending` y `doctor` los reporta como no confirmados (estado UNKNOWN con motivo `schema_unverified`) hasta que un fixture real los valide. |
| **Riesgo de versión** | Hermes está en evolución activa (RESEARCH §3 lo posiciona 5.º); su DB puede cambiar. Mismo tratamiento que opencode. |

### 2.4 antigravity (Google)

| Aspecto | Detalle |
|---|---|
| **Nota de prioridad** | Implementado ANTES de hermes (§12): el host de desarrollo SÍ tiene Antigravity instalado con sesiones reales (`~/.gemini/antigravity` — desktop app activo — y `~/.gemini/antigravity-ide`). |
| **Detectar que corre** | Proceso `Antigravity.exe` (Electron, varios procesos) — patrón `antigravity`. |
| **Rutas** | Almacena por familia: `~/.gemini/antigravity` (desktop app), `~/.gemini/antigravity-ide` (IDE VS Code fork), `~/.gemini/antigravity-cli` (`agy`), `~/.gemini/antigravity-backup` (duplicado), `~/.gemini/antigravity-browser-profile` (perfil Chromium — NO es fuente de sesiones). El manifiesto declara SOLO `antigravity` y `antigravity-ide` (el backup duplica conversaciones por uuid; el browser-profile es caché de navegador; `agy` no está instalado en el host → documental). |
| **Actividad** | Un transcript JSONL POR conversación: `brain/<uuid>/.system_generated/logs/transcript.jsonl` (y `transcript_full.jsonl` + chunks). Una línea por paso, keys top-level: `created_at` (RFC3339), `source` (MODEL/SYSTEM/USER_EXPLICIT), `type` (GENERIC/PLANNER_RESPONSE/USER_INPUT/SYSTEM_MESSAGE/CHECKPOINT), `status` (DONE/RUNNING/ERROR), `step_index`, `input_tokens`/`output_tokens`/`cache_read_tokens` (enteros POR PASO → se SUMAN por sesión), `tool_calls`, `content`/`thinking` (descartados, §6.2). |
| **Campos extraídos** | session_id (uuid del directorio), timestamps, tokens (input/output/cache_read, sumados), `turns`/`tool_calls` (contadores), `parent_agent_id` (solo enlace verificado padre→hijo), estado §1.5, `model` (cuando `conversations/<uuid>.db` lo expone → `samples.model`). `cost_source: none`. |
| **Metadatos laterales (v1.19)** | Best-effort, read-only, sin fallar el escaneo: `agyhub_summaries_proto.pb` (ambas raíces; repetitive field 1 → id + summary {field 1 título, field 9 workspace `file://`}) da título real + ubicación → `agent_locations` LOCAL-ONLY (`title` v1.7 del esquema; el título JAMÁS viaja en `--json`/export). `conversations/<uuid>.db` (SQLite, `mode=ro`): tabla `gen_metadata (idx, data BLOB)` → blob field 1 {field 19 slug, field 21 display name}: última fila con slug no vacío; si ninguna, última con display name. Las conversaciones solo-`.pb` (blobs opacos/comprimidos) quedan con modelo UNKNOWN. |
| **Subagentes (v1.19)** | Cada subagente tiene su propio `brain/<hijo-uuid>/` (transcript y muestra propias); el directorio del PADRE contiene `.system_generated/subagents/<hijo-uuid>.json` con `conversationId` = uuid del hijo (captura real 2026-12-30). El parser lee `conversationId` (enlace verificado → `parent_agent_id` > `<harness>:<padre-uuid>`, también en attrs; el store lo persiste en `agents.parent_agent_id`, D6/X2, de modo que `status` anida al hijo bajo su padre) y `subagentDescriptor.role` (fallback `typeName`) SOLO como nombre LOCAL-ONLY del hijo (AG-4: `agent_locations.subagent`, redactado por patrones, jamás en samples/attrs/`--json`); `state`/`spawnStepIndex`/`workspaceUris` jamás se proyectan. Solo se resuelve con padre e hijo presentes en la MISMA raíz y reclamo único; registros malformados, colgantes o ambiguos dejan al hijo como raíz SIN nombre (H2 análogo, nunca adivinar). |
| **Estado derivado (v1.19, AG-5)** | Del ÚLTIMO paso del transcript (campos reales `source`/`type`/`status` y `tool_calls` contados, nunca `content`): si es `MODEL` `PLANNER_RESPONSE` `DONE` con 0 `tool_calls` → `OK`/`turno_succeeded` (turno terminado con la respuesta final del modelo; verificado en el host 2026-12-30: las sesiones terminadas acaban así). Si no, `actividad_reciente` cuando el último paso es reciente (`active_after`), y `historica` cuando no — nunca se inventa éxito. La marca vive en `params.turn` del manifiesto (`done_source`/`done_type`/`done_status`). El transcript NO trae un `idle_outcome` explícito; `conversation_summaries.db` (solo raíz desktop) expone `status` CASCADE_RUN_STATUS (IDLE/BUSY/RUNNING/CANCELING) pero no un resultado de turno → no se usa como outcome. | 
| **Estrategia** | `jsonl_brain` (§3.1): lee cada `brain/<uuid>/` cada ciclo (full-read, como sqlite_table_scan; no hay cursor/dedup — los tokens son por-paso y se suman). Rol por `source`; `type` es la clave del hash de forma (A1). |
| **Verificación** | Forma (keys por `type`) VERIFICADA contra las sesiones reales de ambas raíces del host (2026-12-30): desktop `~/.gemini/antigravity` hash `9b8f729e…` y IDE `~/.gemini/antigravity-ide` hash `b49e1a48…` (formas distintas: tipos/keys distintos; la IDE no trae keys de tokens en `PLANNER_RESPONSE`), ambos registrados en `KnownSchemaHashes`; `doctor` certifica "schema verified against real host fixtures". Sin `cwd`/proyecto en el transcript → `hash: []` (sin project_hash). |
| **Definiciones (v1.19)** | Rutas de definiciones verificadas en el host (2026-12-30): proyecto Dondo `.agents/agents/dondo-code-reviewer.md` y `.agents/skills/dondo-code-review/SKILL.md`; plugin global `~/.gemini/config/plugins/code-review-kit/{plugin.json,agents/code-reviewer.md,skills/code-review/SKILL.md}`. Documentación de Antigravity: proyecto `<workdir>/.agents/agents/<nombre>.md` (o `<nombre>/agent.md`, un nivel), `.agents/skills/<nombre>/SKILL.md`, `.agents/plugins/<plugin>/{agents,skills}/`; personal `~/.gemini/config/agents`, `~/.gemini/config/skills`, `~/.agents/skills` (cross-tool) y plugins `~/.gemini/config/plugins/<plugin>/{agents,skills}/`. Son fuentes por defecto de `sources.toml` (harness `antigravity`); un contenedor `plugins` se recorre un nivel dentro de cada `<plugin>/{agents,skills}` y las skills de plugin se nombran `<plugin>:<skill>` (como Antigravity). El nombre del agente sale del frontmatter `name` (fallback archivo/carpeta), el de la skill del frontmatter `name` (fallback carpeta). Solo frontmatter + huella HMAC (RN-03). **Codex** (verificado en contenedor 2026-12-31, Codex CLI 0.180): agentes custom en TOML `.codex/agents/<nombre>.toml` (proyecto) y `~/.codex/agents/` (global) — scanner lee `name`/`description` y NUNCA guarda `developer_instructions` (solo huella HMAC); skills en `.codex/skills/<nombre>/SKILL.md` (proyecto/global `~/.codex/skills`); `.agents/skills` es cross-tool y ya está declarado (dedupe por ruta física). `~/.codex/prompts/*.md` es un custom prompt deprecado, NO un agente. |
| **Riesgo de versión** | Mismo tratamiento que opencode: la forma se observa en runtime (hash A1); los decoders de `.pb`/`gen_metadata` son tolerantes (malformado → vacío/UNKNOWN, nunca error) y pueden cambiar entre builds de Antigravity. |

### 2.4.1 codex (OpenAI Codex CLI)

| # | Cambio | Sección |
|---|---|---|
| CX-1 | **Harness `codex` con estrategia `jsonl_rollout`** (v1.20): `~/.codex/sessions/YYYY/MM/DD/rollout-<ts>-<uuid>.jsonl` (envelope `{timestamp, ordinal?, type, payload}`) y `archived_sessions/` (plano); un fichero por hilo, full-read por ciclo (sin cursor/dedup), tokens CUMULATIVOS de `token_usage_record.thread_token_usage` (fallback `token_count.info.total_token_usage`, último recurso suma de `usage`), modelo de `turn_context.model`/`token_usage_record.model`, `cwd` de `session_meta.cwd`. `.jsonl.zst` (compresión opcional tras 7 días) se omite honestamente. `cost_source: none`. | §2.4.1, §3.1 |
| CX-2 | **Estado real de turno**: `event_msg` `task_started`/`task_complete` — `task_complete` sin `error` → `OK/turno_succeeded`; con `error` reciente (`stale_after`) → `CRITICAL/agent_turn_failed` (antiguo → `historica`); turno abierto reciente → `OK/turno_en_curso`, rancio → `WARNING/running_sin_avance`; sin eventos de turno → `actividad_reciente`/`historica` por recencia. | §2.4.1 |
| CX-3 | **Subagentes**: `session_meta.parent_thread_id` (+ `agent_role`/`agent_nickname`, o `source.subagent.thread_spawn`) — enlace resuelto SOLO si el padre existe en la misma raíz (auto-referencia/colgante → raíz); nombre LOCAL-ONLY del hijo en `agent_locations.subagent` (convención `<sesión> · <subagente> - <id>`). | §2.4.1, §5 |
| CX-4 | **Título LOCAL-ONLY**: `state_5.sqlite` tabla `threads` (`title`, fallbacks `cwd`/`model`, `rollout_path` para elegir el rollout vigente tras revert) leída en `mode=ro`; `title` es contenido-derivado (se redacta por patrones antes de persistir en `agent_locations.title`, AG-2). Sin BD → sin título (honesto). | §2.4.1, §6.2 |
| CX-5 | **Fixture y hash**: `testdata/fixtures/codex/0.180.0-rollout/` (forma real del binario 0.180.0, contenido sintético; mock local de Responses API) + `state_5.sqlite` sintético; hash `ed3ed915…` en `KnownSchemaHashes`. | §9.2 |

### 2.5 Resumen matriz

| | Windows | macOS | Linux |
|---|---|---|---|
| **claude-code** | `%USERPROFILE%\.claude\projects\...` JSONL; proceso `claude` [A VERIFICAR] | `~/.claude/projects/...` JSONL (TCC a verificar en CI) | `~/.claude/projects/...` JSONL |
| **opencode** | `~/.local/share/opencode/` SQLite v2 (XDG sobre USERPROFILE — O1, **VERIFICADO**; `%LOCALAPPDATA%` descartado) | `~/.local/share/opencode/` SQLite v2 (dual solo como legacy) | `~/.local/share/opencode/` SQLite v2 (dual solo como legacy) |
| **hermes** | `%USERPROFILE%\.hermes\state.db` [A VERIFICAR] | `~/.hermes/state.db` SQLite | `~/.hermes/state.db` SQLite |
| **antigravity** | `%USERPROFILE%\.gemini\antigravity\brain\...` JSONL; proceso `Antigravity` (**VERIFICADO**) | `~/.gemini/antigravity/brain/...` JSONL | `~/.gemini/antigravity/brain/...` JSONL |
| **codex** | `%USERPROFILE%\.codex\sessions\YYYY\MM\DD\rollout-*.jsonl` JSONL; proceso `codex` (**VERIFICADO**, contenedor 0.180.0) | `~/.codex/sessions/...` JSONL | `~/.codex/sessions/...` JSONL |
| **Eventos FS** | ReadDirectoryChangesW (recursivo nativo, por directorio) | kqueue vía fsnotify (SIN FSEvents: requiere cgo); hot set + reconciliación (§2.5) | inotify vía fsnotify (por directorio + hot set) |
| **Procesos** | Toolhelp32 vía gopsutil | sysctl/KINFO vía gopsutil | /proc vía gopsutil |

Estado de verificación por OS (obligación de CI, §9.3): la matriz de CI testea SIEMPRE las tres plataformas. **Linux y macOS son los objetivos principales** del daemon (optimización de rutas del FS e integración de servicio: `systemd --user` / LaunchAgent); **Windows es el entorno de desarrollo interactivo verificado** (go test local + CI windows). La suite de tests de contrato por OS se escribe desde el día 1 para las tres plataformas.
### 2.6 Vigilancia del FS: hot set y límites de descriptores (v1.2)
- **Sin FSEvents:** los bindings de FSEvents requieren cgo y el binario es `CGO_ENABLED=0` (D1); el backend de fsnotify en macOS es **kqueue**. Kqueue abre un descriptor **por archivo** dentro de cada directorio vigilado: vigilar directorios NO evita ese costo (descubrimiento adversarial del propietario: con ~1000 sesiones y el `RLIMIT_NOFILE` por defecto de macOS, soft 256, el watcher falla por EMFILE).
- **RLIMIT_NOFILE:** en POSIX el daemon intenta subir el soft limit hasta el hard limit al arrancar (`getrlimit`/`setrlimit`). En macOS: soft 256, hard típicamente alto **[A VERIFICAR por runner]** — el valor real se registra en `doctor`. Si no puede subirse (o el hard limit no alcanza): hot set más agresivo + warning permanente en `doctor`; nunca un fallo silencioso por EMFILE.
- **Hot set:** solo se vigilan los directorios de proyecto con **actividad reciente**: un directorio está en el hot set si su fuente más reciente tiene actividad dentro de `watcher.hot_window` (default 15 min, configurable). La reconciliación lenta (default 60 s) promueve/demueve directorios del hot set; un directorio frío con actividad nueva se descubre en la reconciliación (latencia ≤ intervalo de reconciliación — riesgo R11) y se promueve de inmediato.
- **Verificación obligatoria en CI (§9.3):** el runner de macOS debe pasar el test de 1000 sesiones (fixture) con aserciones de RLIMIT/EMFILE/hot set. Punto de inseguridad marcado explícitamente por el propietario.
---

## 3. Arquitectura de adaptadores

### 3.1 Capa declarativa (implementada en hito 1)

Un **manifiesto** por harness declara: dónde viven sus fuentes por OS (directorios: la unidad de vigilancia, D9), qué estrategia de parser usar, qué campos se permiten (`allow`), qué campos se hashean con la clave local (`hash`) y qué capacidades expone. Los manifiestos van embebidos en el binario (`internal/harness/manifests/*.yaml` vía `go:embed`) y se pueden **overridear** desde `~/.config/scout/manifests.d/*.yaml` (para adaptarse a una versión local sin recompilar). Validación estricta al cargar; un manifiesto inválido deshabilita solo ese harness.

Estructura consolidada del manifiesto (v1.1):

```yaml
harness: <id>                       # claude-code | opencode | hermes | antigravity
versions: ["*"]                     # OPCIONAL (v1.5, C1): el criterio real es el HASH DEL ESQUEMA observado contra fixtures (schema_observations)
paths:                              # directorios raíz por OS — el watcher vigila DIRECTORIOS, no archivos
  linux:   [...]
  darwin:  [...]
  windows: [...]
strategy: jsonl_line_schema | sqlite_table_scan | json_dir_scan | jsonl_brain   # ver estrategias abajo
params: {...}                       # parámetros de la estrategia (por harness)
allow: [<campos permitidos>]        # allowlist: todo lo demás se descarta en redact (§6.2)
hash: [<campos>]                    # campos que redact convierte a hash con la clave local (§6.2; claude-code: `cwd`, H4)
capabilities: [observe]             # luego: pause, switch_model (§4)
exec: null                          # reservado para WASM o subproceso (§3.2); != null → rechazado en hito 1
```

**Estrategias de parser builtin** (lo declarativo NO es un lenguaje de scripting; son 3 estrategias Go parametrizables que cubren el 80 %):

1. `jsonl_line_schema` — JSONL de transcript (claude-code). Parámetros: `entries` (map `entry.type → fieldmap`; los tipos bookkeeping sin métricas se declaran como conocidos-pero-descartados para no inflar `unknown_lines`, H5), `usageEntry`, `dedup_key` (v1.3, H1: campo de deduplicación del usage, default `message.id`), `tolerant: true` (líneas no reconocidas → contador `unknown_lines`, nunca error fatal; alimenta estado UNKNOWN). **Reglas del extractor (v1.3, H1/H6):** (a) **deduplicación de `usage`**: un turno de API se escribe como varias líneas `assistant` consecutivas (una por bloque de stream) y TODAS repiten el mismo `usage` — sumar naive multiplica por el nº de bloques (error de orden de magnitud; ratio cache_read/output real llega a cientos): el extractor agrupa por `dedup_key` (default `message.id`) y se queda con el ÚLTIMO valor visto; (b) **parseo streaming por offset**, jamás cargar el archivo entero (líneas normales de cientos de KB/MB con contenido completo); redacción por campos, nunca sobre la línea cruda (D1); (c) tolerar BOM inicial y CRLF/LF sin romper los offsets del cursor; (d) última línea truncada (append concurrente) → re-parseo desde el offset guardado en la próxima reconciliación; (e) archivos non-transcript compartiendo el directorio del slug → filtrar `*.jsonl` con nombre-uuid y tolerar el resto sin alarmar; (f) subagentes ausentes silenciosamente → su ausencia es dato, no fallo (H2).
2. `sqlite_table_scan` — SQLite de sesión (opencode.db, state.db). Parámetros: `tables` (nombre + columnas), `jsonColumns` (columnas JSON con fieldmap interno), `orderBy` (columna incremental para cursor: rowid/timestamp). **Reglas de acceso a SQLite ajeno (v1.1):** (a) apertura **solo lectura** con URI `file:...?mode=ro`; (b) `busy_timeout` (default 2000 ms, configurable); (c) **nunca** se ejecutan pragmas que escriben ni checkpoints forzados (`wal_checkpoint`, `journal_mode`, `VACUUM` prohibidos); (d) **nunca** se escribe en la BD del harness (ni siquiera tablas temporales en ella); (e) como las BD de los harnesses están en modo **WAL**, la lectura concurrente **no bloquea** al proceso del harness ni es bloqueada por él: Scout lee una snapshot consistente sin pedir lock exclusivo; (f) si la BD no está en WAL (journal rollback) y está bloqueada por el harness → error capturado → muestra UNKNOWN con motivo `source_unreadable` + reintento diferido por la reconciliación (sin retry agresivo); (g) leer una BD VIVA en WAL exige acceso de lectura también a `-wal` y `-shm`: Scout requiere permisos de lectura sobre los TRES archivos (`.db`, `-wal`, `-shm`) — POSIX (chmod/grupo/directorio), Windows (FILE_SHARE_READ), macOS (TCC si aplica); **`immutable=1` está PROHIBIDO sobre BD vivas** (solo válido para snapshots congeladas, p. ej. fixtures); si faltan `-wal`/`-shm` o el permiso → UNKNOWN `source_unreadable` (D2); (h) **introspección de schema en runtime (v1.4, O4):** `PRAGMA table_info` + validación por PRESENCIA de tablas/columnas esperadas, jamás DDL hardcodeado (opencode evoluciona con columnas añadidas inline y tiene CUATRO sistemas de marcado de migración); falta lo esperado → UNKNOWN `schema_drift`/`schema_unverified`; (i) **jamás `SELECT *` (v1.4, O4/O5):** proyección explícita de columnas (hay JSON de 14 MB en `kv` y `part.data` con textos de 14k+ chars) y parseo quirúrgico de SOLO las claves JSON declaradas, jamás el objeto completo; (j) **-wal huérfanos (v1.4, O7):** si el proceso del harness murió dejando `-wal`/`-shm`, el read-only puede no ver los datos del WAL → datos "atrás en el tiempo" hasta que alguien checkpointee; NUNCA forzar checkpoint (prohibición de (c) se mantiene); timestamps epoch-ms en todas las columnas `time_*`; (k) **columnas candidatas, no DDL (v1.5, C1/D7):** el manifiesto describe cada dato como lista ORDENADA de columnas candidatas; al arrancar, el parser inspecciona (`PRAGMA table_info`) qué existe y construye un PLAN DE LECTURA — columna crítica faltante → UNKNOWN con motivo `schema_drift`; opcional faltante → campo vacío; el campo `versions` del manifiesto pierde sentido (los datos reales mezclan 1.2.24→2.4.3): el criterio es el HASH DEL ESQUEMA contra los fixtures conocidos (`schema_observations`); (l) **extracción DENTRO de SQLite (v1.5, C2):** consultas con columnas explícitas y los campos de `session_message.data`/`session_part.data` obtenidos con `json_extract` EN LA PROPIA CONSULTA SQL — el contenido (texto, input) NUNCA llega a la memoria del daemon; `kv` fuera de las tablas permitidas (resuelve el JSON de 14 MB). **[A VERIFICAR]:** que el driver puro-Go (`modernc.org/sqlite`) exponga las funciones JSON de SQLite — plan B si no (comportamiento por defecto hasta confirmar): parseo quirúrgico en Go tras proyección de columnas, lo ya especificado; el diseño NO depende del check sin verificarlo (R16); (m) **deny-list dura (v1.5, C3):** además de la allowlist, deny explícito (`credential`, `account`, `session_share`, `kv`, `auth.json`, `service.json`); REGLA DE CARGA: se rechaza cualquier manifiesto que referencie esas tablas/archivos (en allow, hash, tables o json_keys); (n) **solo tablas v2 (v1.5, C4):** leer únicamente `session_v2`, `session_message`, `session_part`; PROHIBIDAS las congeladas `session`, `message`, `part`; test de regresión obligatorio de no-duplicación (§9.2); (o) **las reglas de lectura (a)–(j) son TESTS de la estrategia (v1.5, G1, §9.3), no solo notas de diseño; (p) **harness cerrado (v1.5, G2):** con el proceso del harness muerto y WAL sin checkpoint, el `-shm` puede NO existir — HALLAZGO VERIFICADO en el host: `modernc.org/sqlite` en `mode=ro` SÍ abre la BD y CREA el `-shm` (recuperación del wal-index; SQLite upstream devolvería `SQLITE_READONLY_RECOVERY` — diferencia específica del driver puro-Go, re-verificable en CI en mac/linux: **[A VERIFICAR en CI por plataforma]**). Comportamiento ELEGIDO: **fail-closed** — la estrategia NO delega en el driver ni permite la recreación del `-shm` (sería escribir en el árbol del harness): pre-check de acceso a los TRES archivos ANTES de abrir; falta `-wal`/`-shm` → UNKNOWN con motivo `source_unreadable` + reintento por reconciliación (los datos recientes viven SOLO en el WAL: una lectura parcial no se reporta como confiable). El fixture G2 (§9.1) fija el comportamiento elegido y aserciona que los datos del WAL jamás se reportan como frescos.
3. `json_dir_scan` — legacy opencode `storage/` (un JSON por session/message/part). Parámetros: `layout` (session/message/part), `fieldmaps` por tipo.

Todo lo que no quepa en estas 3 estrategias queda para la **capa ejecutable** (3.2), no se fuerza.

### 3.2 Capa ejecutable (DISEÑADA, FUERA DEL HITO)

Para el 20 % que necesita lógica real (transcodificar formatos raros, correr un binario del vendor en modo observación, etc.). El manifiesto reserva el campo (`exec: null` hoy). Interface definida, sin implementaciones:

```go
// internal/harness/exec/exec.go — SIN IMPLEMENTACIÓN en hito 1
type ExecutableAdapter interface {
    // Open arranca la fuente y devuelve un stream de eventos ya en el modelo común.
    // El manifiesto declara el habitat: wasm | subprocess.
    Open(ctx context.Context, cfg SourceConfig) (EventStream, error)
}

type EventStream interface {
    Events() <-chan MetricEvent   // solo métricas redactadas; contratos de §6
    Err() <-chan error
    Close() error
}
```

Habitat previsto (decisión futura, ambos compatibles con binario estático):
- **WASM** con `wazero` (runtime puro-Go, mantiene `CGO_ENABLED=0`): el adapter es un módulo `.wasm` embebido o cargado de disco; sandbox de capacidad: sin FS ni red salvo los archivos fuente declarados.
- **Subproceso**: binario del adapter con contrato JSONL por stdio, timeout, kill al cerrar, sin herencia de env, y **prohibida la red**. Requiere verificación de firma del binario del adapter (post-hito; ver §10.3).

**Regla de hito:** un manifiesto con `exec:` distinto de `null` se rechaza al cargar (feature-flag ausente); el campo ya está reservado para no migrar formatos después.

### 3.3 Manifiestos de ejemplo (uno por harness)

**claude-code** (v1.5, H1–H4; VERIFICADO con captura real de claude-code 2.1.347 (mock Anthropic, 2026-12-15): el esquema de línea (tipos `assistant`/`user` + 15 bookkeeping) está verificado contra la captura real en `testdata/fixtures/claude-code/2.1.347-capture/`; el mock solo fija el texto del modelo, no altera el formato de sesión que escribe Claude Code. Siguen DOCUMENTALES (sin captura real) los caminos de `subagents/`, `tool_use`/`tool_result` y `resume`):
```yaml
harness: claude-code
# (v1.5, C1: sin versions — el criterio es el hash del schema observado contra fixtures (schema_observations); ~15 tipos que cambian entre builds)
paths:
  linux:   ["~/.claude/projects"]
  darwin:  ["~/.claude/projects"]
  windows: ["%USERPROFILE%\\.claude\\projects"]
strategy: jsonl_line_schema
params:
  glob: "*.jsonl"                     # nombre-uuid; non-transcripts del dir del slug → tolerados sin alarmar (H6d)
  dedup_key: message.id               # H1: un turno API = N líneas `assistant` con el MISMO usage → dedup por id, último valor gana
  usage_at: message.usage             # H3: usage NO es top-level
  entries:
    assistant:
      model: [message.model]             # C1: lista ORDENADA de candidatos (por presencia)
      usage: [message.usage, usage]      # C1: candidatos (usage top-level en versiones viejas)
    user: { kind: "doble-semantica" } # H5: prompt humano (content string) vs tool_result (content[0].type + toolUseResult)
    known_discarded: [summary, attachment, ai-title, custom-title, agent-name,
                      permission-mode, file-history-snapshot]   # H5: bookkeeping → no inflan unknown_lines
extra_paths:                          # H2: subagentes del MISMO harness
  - "<session-uuid>/subagents/agent-<agentId>.jsonl"   # isSidechain: true; agentId = nombre de archivo
allow: [timestamp, uuid, sessionId, type, isSidechain, agentId, message.id, version,
        message.model, message.usage.input_tokens, message.usage.output_tokens,
        message.usage.cache_read_input_tokens, message.usage.cache_creation_input_tokens,
        toolUseResult.agentId]
hash: [cwd]                # H4: project_hash desde el CWD de las líneas; NUNCA desde el slug (irreversible/colisionable)
capabilities: [observe]    # luego: pause, switch_model
exec: null                 # reservado para WASM o subproceso
cost_source: none          # H3: cost/duration NO existen en el transcript (cómputo local por tabla de precios si se quiere)
```

**opencode** (v1.5, D1–D7/C1–C5: manifiesto REAL con columnas-candidatas, `json_extract` en la SQL, deny dura y estados E1):
```yaml
harness: opencode
# (v1.5, C1: sin versions — los datos reales del host mezclan 1.2.24→2.4.3; el criterio es el HASH DEL
#  ESQUEMA observado contra los fixtures conocidos (schema_observations); el DDL no es contrato)
installed_check:                         # D3: "instalado" = existencia de DATOS, no PATH ni binario
  primary:   ["~/.local/share/opencode"]              # datos (D1: se resuelve en las 3 OS respetando XDG_DATA_HOME)
  secondary: ["%LOCALAPPDATA%\\opencode"]             # D1: SOLO para detectar "instalado sin datos"
paths:                     # XDG sobre USERPROFILE incluso en Windows (O1, verificado)
  linux:   ["~/.local/share/opencode"]
  darwin:  ["~/.local/share/opencode"]
  windows: ["~/.local/share/opencode"]
strategy: sqlite_table_scan                # D2: fuente primaria
params:
  db: "opencode.db"                          # journal_mode=wal activo; -wal de 17 MB no checkpointeado (O2/O7)
  read_only_uri: "file:opencode.db?mode=ro"  # + busy_timeout; exige acceso a -wal/-shm (O7); reglas = tests G1 (§9.3)
  introspect: true                           # D7/O4: PRAGMA table_info en runtime; jamás DDL fijo
  columns_as_candidates: true                # C1: cada dato = lista ORDENADA de columnas candidatas → plan de lectura
  json_extract: true                         # C2: json_extract EN la SQL (contenido jamás en memoria del daemon)
  json_extract_fallback: surgical            # C2 plan B [A VERIFICAR] JSON1 en modernc (R16): proyección de columnas
                                             # + parseo quirúrgico en Go de SOLO data
  tokens_source: session_v2_columns          # O5: PRIMARY = columnas agregadas; session_message solo serie temporal (R14)
  tables:
    session_v2:                              # tabla plana: vive casi todo (O5)
      columns:                               # C1: nombre → lista ORDENADA de columnas candidatas
        id: [id]
        project_id: [project_id]
        parent_id: [parent_id]               # subagentes/child (D6 → parent_agent_id en el modelo)
        directory: [directory, directory_path]   # ejemplo de candidatas si renombra entre builds
        title: [title]
        version: [version]
        agent: [agent]
        model: [model]                       # NO es texto plano: es una columna JSON (ver json_extract abajo)
        cost: [cost]
        tokens_input: [tokens_input]
        tokens_output: [tokens_output]
        tokens_reasoning: [tokens_reasoning]
        tokens_cache_read: [tokens_cache_read]
        tokens_cache_write: [tokens_cache_write]
        time_created: [time_created, created_at]   # ejemplo de alternativa histórica
        time_updated: [time_updated, updated_at]
        time_busy: [time_busy]
        time_idle: [time_idle]
        idle_outcome: [idle_outcome]
        time_suspended: [time_suspended]
        resume_attempts: [resume_attempts]
        time_compacting: [time_compacting]
      optional: [tokens_reasoning, tokens_cache_read, tokens_cache_write,
                 time_suspended, resume_attempts, time_compacting]
      # C1: columnas NO listadas en `optional` son CRÍTICAS (faltantes → UNKNOWN schema_drift)
      # Refinamiento documentado (hallazgo de la implementación M1.3b contra datos reales
      # del host): session_v2.model NO es texto plano — es JSON {"id","providerID","variant"}
      # → se extrae por json_column (json_extract sobre la PROPIA columna `model`), no
      # sobre $.data; por eso model sigue en `columns` y las claves van en `json_extract`.
      json_extract:
        model_id: { column: model, path: "$.id" }
        model_provider: { column: model, path: "$.providerID" }
        model_variant: { column: model, path: "$.variant" }   # [A VERIFICAR con fixtures: presencia de variant entre builds]
    session_message:                         # serie temporal POR MENSAJE (no fuente de agregados)
      columns:
        id: [id]
        session_id: [session_id]
        type: [type]
        seq: [seq]
        time_created: [time_created]
        time_updated: [time_updated]
      json_extract:                          # C2: leído por json_extract EN la SQL (quirúrgico)
        agent: "$.agent"
        model_provider: "$.model.providerID"
        model_id: "$.model.id"
        model_variant: "$.model.variant"     # [A VERIFICAR con fixtures: presencia de variant]
        cost: "$.cost"
        tokens_input: "$.tokens.input"
        tokens_output: "$.tokens.output"
        tokens_reasoning: "$.tokens.reasoning"
        tokens_cache_read: "$.tokens.cache.read"
        tokens_cache_write: "$.tokens.cache.write"
        finish: "$.finish"
        raw_finish: "$.rawFinish"
        outcome: "$.outcome"                 # solo en type='idle' (fin de turno; E1)
        time_created: "$.time.created"
        time_completed: "$.time.completed"
        time_streamed: "$.time.streamed"
        time_first_token: "$.time.firstToken"
      # C2: toda clave fuera de esta lista no existe para el parser (content jamás se proyecta)
    session_part:                            # actividad de tools (jamás state.input/content/error)
      columns:
        message_id: [message_id]
        ordinal: [ordinal]
        session_id: [session_id]
        type: [type]
        call_id: [call_id]
      json_extract:
        part_type: "$.type"
        name: "$.name"
        executed: "$.executed"
        state_status: "$.state.status"
    project:
      columns:
        id: [id]
        worktree: [worktree]
        vcs: [vcs]
        time_created: [time_created]
        time_updated: [time_updated]
      json_extract: {}
deny: [credential, account, session_share, kv, auth.json, service.json,
       event, event_sequence, session, message, part, storage/*]
  # C3 deny dura: REGLA DE CARGA — se rechaza cualquier manifiesto que referencie estas tablas/archivos
  # (en allow, hash, tables o json_keys). C4: session/message/part congeladas PROHIBIDAS.
allow: [id, version, agent, model, model_id, model_provider, model_variant,
        cost_usd, tokens_input, tokens_output, tokens_reasoning,
        tokens_cache_read, tokens_cache_write, time_created, time_updated,
        time_busy, time_idle, idle_outcome, parent_agent_id, parts_running,
        tool_calls, seq_last, schema_hash, tokens_source]
hash: [directory, project_id]                # directory con FORWARD slashes incluso en Windows (O1) — no normalizar asumiendo \
states: opencode_e1                          # D5/C5: estados específicos (§2.2) — CRITICAL por idle_outcome=failed
                                             # con motivo propio `agent_turn_failed`
capabilities: [observe]                      # luego: pause, switch_model
exec: null                                   # reservado para WASM o subproceso
cost_source: session_column                  # O5/D4: cost REAL agregado por sesión; 0.0 es DATO VÁLIDO
confidence: measured                         # D4: opencode expone valores directos
# json_dir_scan (storage/ JSON) = ESTRATEGIA DE COMPATIBILIDAD (D2): desactivada sin dirs JSON de
# sesiones (en el host no existen; migración completa)
```

**hermes** (SQLite `state.db` — schema **[A VERIFICAR]** con fixtures; construcción diferida, §12):

```yaml
harness: hermes
versions: ["*"]
paths:
  linux:   ["~/.hermes"]
  darwin:  ["~/.hermes"]
  windows: ["%USERPROFILE%\\.hermes"]         # [A VERIFICAR]
strategy: sqlite_table_scan                  # state.db; solo lectura (§3.1)
params:
  tables:
    session: { columns: [id, created_at, updated_at, model, provider], orderBy: rowid, verify: pending }
allow: [timestamp, model, usage.input_tokens, usage.output_tokens, type]
hash: [project_slug]
capabilities: [observe]
exec: null
```

Nota: el manifiesto claude-code está VERIFICADO con captura real 2.1.347 (mock Anthropic, 2026-12-15) — el esquema de línea está verificado; `subagents/`, `tool_use`/`tool_result` y `resume` siguen documentales (ORD v1.3). El manifiesto opencode es REAL (v1.4, O1–O5: verificado contra datos del host); los `params` de hermes y la ruta Windows de hermes son las incertidumbres declaradas restantes; `doctor` las lista como `verify: pending` (estado UNKNOWN con motivo `schema_unverified`) hasta que fixtures reales (§9.1) las validen.
---

## 4. Manifiesto de capacidades

Cada manifiesto declara capacidades (`capabilities: [observe]` en el formato consolidado §3.1); el runtime las usa para (a) decidir qué acciones existen hoy (hito 1: ninguna además de observar) y (b) en el futuro, habilitar/deshabilitar comandos. El manifiesto de capacidades es el contrato que después usa la central/CLI para no ofrecer acciones que el harness no soporta (misma filosofía que `capabilities()` de ARCHITECTURE-FLEET §2.1).

| Acción | claude-code | opencode | hermes | Hito 1 |
|---|---|---|---|---|
| `observe.sessions` | disk_scrape JSONL | disk_scrape SQLite/JSON | disk_scrape state.db | `enabled` |
| `observe.usage` | tokens+costo (transcript) | tokens (+costo si DB lo expone) | tokens/costo según DB | `enabled` (mejor esfuerzo) |
| `observe.model` | sí (campo transcript) | sí (message data) | sí (según DB) | `enabled` |
| `observe.otlp` | posible (OTel nativo) | no documentado | frames ACP efímeros | **futuro** (fuente central) |
| `pause` / `resume` | no implementado | no implementado | no implementado | `disabled` (reservado) |
| `set_model` | no implementado | no implementado | no implementado | `disabled` (reservado) |
| `deploy` / `spawn` | no | no | no | `disabled` (reservado) |

Reglas:
- Una acción `disabled` no aparece en la CLI ni en `status --json` como disponible; solo como `capability: disabled` para introspección.
- En hito 1 el daemon escribe capacidades en `meta`/`agents` (JSON) — el campo que la central esperará en `/fleet/register` (§11). Las acciones reservadas corresponden a la tabla `commands` (§5), creada vacía y sin uso en este hito.

---

## 5. Esquema consolidado del buffer SQLite (v1.2)

Archivo: `<datadir>/buffer.db` (WAL). Un solo escritor (daemon o CLI one-shot con lock). La CLI abre `mode=ro`; `busy_timeout: 2000 ms`. `schema_version` actual: **1.8** (v1.4 → 1.5: añade `dedup_sources`/`dedup_state`; v1.5 → 1.6: añade las tres tablas de definiciones; v1.6 → 1.7: añade la columna LOCAL-ONLY `agent_locations.title`; v1.7 → 1.8: añade la columna LOCAL-ONLY `agent_locations.subagent`; los buffers antiguos migran en la apertura del escritor, y los DATOS del `parser_state.json` legado llegan por la migración atómica del arranque del daemon — T2). El esquema queda consolidado en **6 tablas de contrato + 1 auxiliar interna + 2 LOCAL-ONLY (`agent_locations`, v1.6/v1.7/v1.8; `dedup_sources`/`dedup_state`, v1.5-del-esquema — Encargo re-acotado 5)**:

```sql
-- LOCAL-ONLY (v1.5 del esquema — Encargo re-acotado 5): estado de dedup H1
-- POR FILAS (ya no el documento JSON parser_state.json). FUERA del contrato
-- de sync: jamás en samples, attrs, sync_outbox, cursors ni export. El CWD
-- del estado JAMÁS se persiste (§6.2: viaja solo por redact — hoy solo en
-- memoria del daemon entre pasadas; tras reinicio lo restaura la próxima
-- línea con cwd). Escritura incremental (lote por fuente = dif de la
-- pasada: upserts de ids nuevos/cambiados + deletes de evictados — jamás
-- se materializa el árbol, hereda la garantía del Save streaming que
-- reemplaza) y carga por fuente bajo demanda (O(estado activo)).
-- dedup_sources: fila-meta por fuente (la MISMA clave fuente-segura que
-- cursors.fuente, C4 — el estado viaja con su cursor).
CREATE TABLE dedup_sources (
  fuente        TEXT PRIMARY KEY,  -- fuente-segura (misma clave que cursors.fuente, C4)
  first_seen_ms INTEGER NOT NULL,  -- epoch ms de la primera línea de la fuente
  last_seen_ms  INTEGER NOT NULL,  -- epoch ms de la última (orden de actividad para el cap GLOBAL)
  last_timestamp TEXT,              -- ISO 8601 cruda de la última línea con timestamp
  model         TEXT,              -- último modelo visto (allowlist)
  version       TEXT,              -- versión del CLI del harness (insumo de drift, H3)
  session_id    TEXT,              -- id de sesión nativo (allowlist)
  tool_calls    INTEGER NOT NULL DEFAULT 0,  -- bloques tool_use (SOLO conteo)
  spawned       TEXT,              -- JSON array de agentIds sembrados (H2: ids nativos, sin contenido)
  next_ord      INTEGER NOT NULL DEFAULT 0,  -- secuencia FIFO por fuente (ord de la próxima entrada)
  updated_at    INTEGER NOT NULL   -- epoch ms del último toque (retención/poda de fuentes dormidas, §6.1)
);
-- dedup_state: filas de usage dedupado por (fuente, message.id) — ÚLTIMO
-- valor gana (H1). '__consolidated__' es la entrada sintética del cap
-- (suma de evictados: los totales acumulados quedan EXACTOS). POR QUÉ por
-- (fuente, id) y no por fuente: el dedup es por message.id DENTRO de una
-- fuente y la consolidación FIFO evicta por id — la fila por id permite
-- upserts/deletes incrementales sin tocar el resto de la fuente y mantiene
-- el orden FIFO como columna (los escalares de la fuente van en
-- dedup_sources, sin JSON anidado salvo `spawned`).
CREATE TABLE dedup_state (
  fuente        TEXT NOT NULL,
  id            TEXT NOT NULL,     -- message.id (H1) o '__consolidated__'
  input_tokens      INTEGER NOT NULL DEFAULT 0,
  output_tokens     INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,   -- cache_read_input_tokens (H3)
  cache_creation_tokens INTEGER NOT NULL DEFAULT 0, -- cache_creation_input_tokens (H3)
  ord           INTEGER NOT NULL,  -- orden FIFO dentro de la fuente (frente = MIN(ord))
  PRIMARY KEY (fuente, id)
);
-- el frente del FIFO por fuente (evicción del cap: ORDER BY ord LIMIT n).
CREATE INDEX idx_dedup_state_ord ON dedup_state(fuente, ord);

-- meta: estado del sistema (v1.1: añade host_id y hash_key_id para el sync futuro)
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,          -- 'schema_version', 'identity_version' (v1.7/I1: versión del contrato de identidad), 'identity_migrated' (v1.7/I4: filas fusionadas por la migración 1.3→1.4), 'host_id', 'hash_key_id', 'daemon_lock_file', 'daemon_pid',
                                   -- 'install_uid' (uuid estable p/ §11), 'last_reconcile'
  value TEXT NOT NULL
);

-- agentes descubiertos (una fila por agente/sesión nativa de un harness)
CREATE TABLE agents (
  agent_id      TEXT PRIMARY KEY,  -- '<harness>:<id-nativo>' (contrato de identidad v1, v1.7/I1: SOLO harness + id nativo de sesión; NUNCA ruta, versión del harness ni hash de proyecto. La PK ES la restricción UNIQUE sobre la composición: la misma sesión nativa → UNA fila; el upsert fusiona, no duplica)
  harness       TEXT NOT NULL,
  version       TEXT,              -- versión del harness inferida (si se pudo determinar)
  project_hash  TEXT,              -- hash local del slug/ruta de proyecto (§6.2; NUNCA la ruta en claro; DATO de correlación, no identidad — I1)
  parent_agent_id TEXT,            -- D6/X2 (v1.5): relación raíz→subagente (opencode: parent_id de session_v2); NULL = sesión raíz; el conteo de "agentes" en status es de SESIONES RAÍZ (presentación, X2)
  first_seen    INTEGER NOT NULL,  -- epoch ms
  last_seen     INTEGER NOT NULL   -- epoch ms
);
CREATE INDEX idx_agents_harness ON agents(harness, last_seen DESC);

-- muestras: cada medición de estado de un agente (el corazón del hito 1)
CREATE TABLE samples (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,   -- = sync_seq (monótono local, patrón fleet_events.seq)
  agent_id    TEXT NOT NULL REFERENCES agents(agent_id),
  ts          INTEGER NOT NULL,    -- epoch ms
  model       TEXT,                -- nombre del modelo (allowlist)
  tokens      INTEGER,             -- tokens del periodo de la muestra (in+out; desglose en attrs si existe)
  estado      TEXT NOT NULL,       -- 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN'  (§1.5)
  confidence  TEXT NOT NULL,       -- 'measured' | 'estimated'                    (§1.5)
  attrs       TEXT                 -- JSON SOLO-MÉTRICAS (allowlist; ≤ 8 KB; incluye status_reason, cost_usd si la fuente lo da, conteo de tool calls). Nada de contenido.
);
CREATE INDEX idx_samples_agent_ts ON samples(agent_id, ts DESC);
CREATE INDEX idx_samples_estado ON samples(estado, ts DESC);
-- rollup horario (v1.2, C5): agregados derivados de samples ANTES de podar el crudo;
-- el borrado del crudo a 7 días no pierde las series largas
CREATE TABLE samples_rollup (
  bucket_start INTEGER NOT NULL,      -- epoch ms alineado a 1 hora
  agent_id     TEXT NOT NULL REFERENCES agents(agent_id),
  tokens_in    INTEGER NOT NULL DEFAULT 0,   -- desglose si la fuente lo provee (attrs); si no, total en tokens_in
  tokens_out   INTEGER NOT NULL DEFAULT 0,
  cost_usd     REAL,                         -- si disponible en la fuente
  max_estado   TEXT NOT NULL,                -- máxima severidad del bucket (OK < WARNING < CRITICAL; UNKNOWN se cuenta aparte)
  samples      INTEGER NOT NULL,             -- nº de muestras del bucket
  PRIMARY KEY (bucket_start, agent_id)
);

-- cursores del watcher/extractor (por fuente; el watch es por DIRECTORIO, el cursor por fuente)
CREATE TABLE cursors (
  fuente      TEXT PRIMARY KEY,    -- ruta RELATIVA al root vigilado con slug hasheado (p. ej. `<H1>/<uuid>.jsonl`) o identificador de tabla: NUNCA ruta absoluta en claro (C4). v1.7/I5: la entrada se NORMALIZA antes de hashear (separadores /, mayúsculas y formas cortas 8.3 de Windows) — dos variantes de la misma ruta producen la MISMA clave
  cursor      TEXT NOT NULL,       -- offset de archivo | rowid/orderBy
  inode       TEXT,                -- inodo/file-id del OS (sobrevive a renombres de transcript)
  updated_at  INTEGER NOT NULL
);

-- RESERVADA Y VACÍA en hito 1: canal de control futuro (§4)
-- (id, agente, acción, estado, ts). El daemon solo la crea; ningún comando la llena.
CREATE TABLE commands (
  id       TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL,
  action   TEXT NOT NULL,          -- 'pause' | 'switch_model' | 'deploy' | ...
  estado   TEXT NOT NULL,          -- 'pending' | 'accepted' | 'rejected' | 'done' | 'failed'
  ts       INTEGER NOT NULL
);

-- outbox de sincronización futura (NO se envía en hito 1; solo se marca)
CREATE TABLE sync_outbox (
  sync_seq  INTEGER PRIMARY KEY,   -- samples.id u otros eventos push-ables
  kind      TEXT NOT NULL,         -- 'sample' | 'state_change' | 'drift' | 'warning' | 'critical'
  payload   TEXT NOT NULL,         -- JSON ya redactado y TRUNCADO A 8 KB (límite S6a)
  ready_at  INTEGER NOT NULL,
  sent_at   INTEGER                -- NULL = pendiente (para el push futuro)
);

-- AUXILIAR INTERNA (no parte del contrato de sync): registro de shapes observados
-- para alimentar UNKNOWN: schema_drift y schema_unverified (A1) (§1.5, §9.5)
CREATE TABLE schema_observations (
  harness TEXT NOT NULL, strategy TEXT NOT NULL,
  schema_hash TEXT NOT NULL,       -- hash estable del shape observado (claves de entries/columnas)
  first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
  sample_ok INTEGER NOT NULL, sample_unknown INTEGER NOT NULL,
  PRIMARY KEY (harness, strategy, schema_hash)
);

-- LOCAL-ONLY (v1.6, L1): ubicación del agente y nombre legible. FUERA del
-- contrato de sync (jamás en samples, attrs, sync_outbox, cursors, export
-- por defecto ni logs; paths.path_policy solo relaja el export y el push
-- futuro — NUNCA status local). La ruta en claro vive SOLO aquí (y en la
-- presentación local de la tabla de status). NO viaja en el push futuro: si
-- la central la quisiera sería una decisión posterior con path_policy.
CREATE TABLE agent_locations (
  agent_id          TEXT PRIMARY KEY,  -- '<harness>:<id-nativo>' (contrato de identidad v1, I1; FK lógica a agents — sin REFERENCES: agents se poda antes). PK = agent_id: el upsert NO puede crear filas distintas por variación de la ruta (la ruta dejó de estar en la clave, I5)
  working_directory TEXT,              -- ruta del proyecto en claro (LOCAL-ONLY); NULL = desconocida (no se reconstruye desde el slug, R5/H4)
  host              TEXT NOT NULL,     -- host_id de meta (§5, sync futuro); no viaja
  display_name      TEXT NOT NULL,     -- nombre legible: '<carpeta-del-proyecto> <id-corto-de-sesión>' (p. ej. 'mi-proyecto b3f5F'); el título de la sesión NO se usa (contenido derivado del prompt, v1.6 L3)
  title             TEXT,              -- v1.7 (esquema): título real de la sesión (Antigravity/Codex; LOCAL-ONLY, texto derivado del contenido, redactado por patrones) — fallback de etiqueta local solo si no hay proyecto; jamás en display_name/--json/export; NULL = desconocido
  subagent          TEXT,              -- v1.8 (esquema): nombre LOCAL-ONLY del subagente verificado (descriptor role/typeName del enlace padre→hijo; redactado por patrones) — la tabla local lo muestra como token de agente de '<sesión> · <subagente> - <id-corto>'; jamás en display_name/--json/export; NULL = no es subagente verificado
  updated_at        INTEGER NOT NULL   -- epoch ms
);
```

**Contrato de identidad (v1.7, Encargo 7 — I1–I6).** El `agent_id` es el identificador de sincronización futuro (§11): su composición es un CONTRATO versionado.

- **Composición (identidad v1, `meta.identity_version = 1`):** `agent_id = harness + ':' + id-nativo-de-sesión`. Datos estables del harness, nada más. La `fuente-segura` (hash de ruta, C4) sigue existiendo como DATO — clave de `cursors` y del estado de dedup (H1) — pero dejó de ser parte de la IDENTIDAD: era la causa latente de duplicados (la misma sesión nativa con la ruta variada — barras/mayúsculas/8.3 de Windows, o dos versiones del código componiendo la fuente distinto — producía dos filas del mismo agente).
- **id-nativo por harness:**
  - *opencode:* el id de `session_v2` (`ses_…`) es GLOBAL en la BD única del usuario (un solo root por manifiesto, D1) — `opencode:ses_…`, sin colisión cross-fuente.
  - *claude-code:* raíz = session-uuid (UUIDv4: global en la práctica); subagente = `<session-uuid>/<agentId>` — el `agentId` del archivo (`agent-<agentId>.jsonl`, H2) NO es único entre sesiones y se desambigua con el uuid del PADRE tomado del LAYOUT del harness (`<session-uuid>/subagents/…`), que es el MISMO uuid que verifica el enlace spawn del padre (`toolUseResult.agentId`, H2). El `sessionId` de las líneas del subagente NO entra en la identidad: puede no coincidir con el dir tras copias/reanudaciones del transcript (hallazgo del test del Encargo 7). El uuid es un identificador NATIVO de sesión del harness (hex canónico) — NO es una ruta de máquina: no varía por separadores/mayúsculas/8.3. Sin slug ni cwd: nada derivado de ruta entra en la identidad.
  - *hermes (diferido):* si al validar sus fixtures sus ids de sesión resultan por-BD con múltiples roots declarados, exigirá desambiguación NATIVA — y por la regla I6, migración.
- **Unicidad (I2):** la PK de `agents` sobre `agent_id` es la restricción UNIQUE de la composición: dos pasadas sobre la misma sesión nativa producen el mismo agent_id y el upsert los fusiona (min first_seen, max last_seen) — la segunda fila es imposible.
- **Regla de migración (I6):** un cambio de la composición del `agent_id` exige: (a) bump de `schema_version` del buffer, (b) bump de `meta.identity_version`, (c) migración de TODAS las filas existentes (agents/samples/samples_rollup/agent_locations/sync_outbox/commands) a la composición nueva — PROHIBIDO cambiar la fórmula sin migración: el buffer jamás mezcla dos composiciones.
- **Consumidores del `agent_id` (verificados, v1.7):** `samples`/`samples_rollup`/`commands` (FK), `agent_locations` (PK), payloads de `sync_outbox` (JSON `agent_id` — la migración los reescribe), vistas de status/doctor/export (filtros `LIKE`, extracción del id corto vía ÚLTIMO segmento tras `:` — compatible con la composición nueva de 2 segmentos), dedup/baselines del daemon (mapas en memoria por agent_id — se reconstruyen al arrancar). El drill-down por run console de managent (futuro) y el push a la central (§11) usan ESTA composición: `identity_version` les dice qué fórmula les habló.

**Diferencias v0.1 → v1.1:** `sessions`+`usage_events`+`interval_metrics`+`agent_instances`+`watch_state` se consolidan en `agents`+`samples`+`cursors` (el agregado por intervalo pasa a ser derivable de `samples`; el agregador mantiene contadores en memoria para los umbrales WARNING). `commands` se añade reservada y vacía. `meta` gana `host_id` y `hash_key_id`. `sync_outbox` se trunca a 8 KB.

**Cambios v1.2:** `samples_rollup` añadida (C5) — el crudo a 7 días se agrega antes de borrarse; `cursors.fuente` y `agent_id` sin rutas en claro (C4); lock por archivo de lock con PID — jamás bloqueo SQLite (C2).

**Cambios v1.5:** `agents.parent_agent_id` añadida (D6/X2) — relación raíz→subagente (opencode: `parent_id` de `session_v2`); NULL = sesión raíz; el conteo de "agentes" en `status` es de SESIONES RAÍZ (presentación, X2); los hijos anidan bajo su padre y el modelo conserva la relación.

**Cambios v1.6 (L1–L6):** `agent_locations` añadida — LOCAL-ONLY (v1.6): la ruta del proyecto en claro vive SOLO ahí y en la presentación local de `status`; el upsert (dentro de la MISMA tx del ciclo) conserva el valor previo cuando una pasada no aporta dato, y la poda de Compact (90 días) limpia las filas sin refresco. `host` viene de `meta.host_id` (el daemon lo escribe si falta). La migración ligera 1.2 → 1.3 solo añade la tabla; los lectores toleran buffers 1.2 aún sin migrar (`LoadAgentLocations` devuelve vacío, nunca error). El nombre legible usa la CARPETA del proyecto + id corto de sesión; el título de opencode queda descartado (L3).

**Cambios v1.7 del esquema (v1.19 del doc, AG-2):** `agent_locations.title` añadida (solo `ALTER TABLE ADD COLUMN` en la migración 1.6 → 1.7, conservando las filas; título NULL = desconocido). Es LOCAL-ONLY y contenido-derivado (texto del resumen de Antigravity): el upsert preserva el valor previo si una pasada no lo aporta; `display_name` no cambia (L3 sigue vigente: `<carpeta> <id-corto>`); la tabla local muestra `<proyecto> · <agente-o-subagente> - <id-corto>` (el título solo como fallback sin proyecto); `--json`, export y sync jamás llevan el título. Los lectores sobre buffers 1.6 sin migrar toleran la ausencia de la columna (`LoadAgentLocations` devuelve title vacío).

**Cambios v1.8 del esquema (v1.19 del doc, AG-4):** `agent_locations.subagent` añadida (solo `ALTER TABLE ADD COLUMN` en la migración 1.7 → 1.8, conservando las filas; NULL = no es subagente verificado). Es LOCAL-ONLY y derivada del descriptor del enlace padre→hijo de Antigravity (`subagentDescriptor.role`, fallback `typeName`; redactada por patrones al persistir): el upsert preserva el valor previo si una pasada no lo aporta; `display_name` no cambia; la tabla local la muestra como token de agente de `<sesión> · <subagente> - <id-corto>`; `--json`, export y sync jamás la llevan. Los lectores sobre buffers 1.7 sin migrar toleran la ausencia de la columna (`LoadAgentLocations` devuelve subagent vacío).

**Cambios v1.7 (Encargo 7, I1–I6):** identidad estable — `agent_id = '<harness>:<id-nativo>'` (contrato de identidad v1, `meta.identity_version = 1`; la fuente-segura dejó de ser parte de la identidad, I1; la PK es la UNIQUE de la composición, I2; desambiguación cross-fuente sin rutas, I3). Migración 1.3 → 1.4 (I4): re-key de las filas legacy `harness:<fuente-segura>:<nativo>`, fusión de duplicados conservando `first_seen`/`last_seen` extremos, re-atribución de samples/rollup/locations/outbox SIN pérdida de muestras (asertada por tests), `parent_agent_id` reescrito y payloads del outbox re-key-eados; `meta.identity_migrated` registra las filas fusionadas. `cursors.fuente` se compone con la ruta NORMALIZADA antes de hashear (I5: separadores/mayúsculas/8.3 de Windows — el daemon elimina los cursores heredados cuya clave cambió; los rowids/offsets se re-derivan en el primer ciclo sin pérdida de datos). Regla I6: cambio de composición ⇒ migración + bump de ambas versiones, jamás mezclar composiciones en un buffer.

**Cambios v1.10 (Encargo re-acotado 5, T1–T3/T7):** el estado de dedup H1 vive POR FILAS en el buffer (`dedup_sources`/`dedup_state`, LOCAL-ONLY — ya no el documento JSON `parser_state.json`, que se migra al primer arranque en UNA tx atómica y se retira). Escritura incremental por lote (dif de la pasada contra el estado previo: upserts/deletes — jamás se materializa el árbol) y carga por demanda (`State(fuente)`: O(estado activo), no O(histórico) — el arranque no carga nada). La política de caps/consolidación FIFO/`__consolidated__`/cap global NO cambia; las fuentes SOLO-en-SQL (dormidas) se consolidan por SQL sin subir su detalle a memoria. `schema_version` 1.4 → 1.5 (solo añade las tablas; el buffer 1.4 migra en la apertura del escritor y el JSON legado en el arranque del daemon). El cursor sigue avanzando en la MISMA tx que las muestras (T1); el lote de dedup va por target DESPUÉS del commit, con su ventana cubierta por idempotencia (T1). File-id nuevo (delete+recreate) → re-parse completo con estado fresco (T3).

**Retención y compactación (defaults configurables en `config.toml`):**
- `samples`: crudo 7 días. La compactación nocturna (o al superar N filas, default 200k) agrega PRIMERO a `samples_rollup` (v1.2, C5) y luego borra el crudo: el borrado NO pierde las series largas. `samples_rollup`: retención larga configurable (default 365 días).
- `agents`: `first_seen`/`last_seen` se retienen mientras haya muestras; filas sin muestras > 90 días se podan.
- `dedup_sources`/`dedup_state` (v1.10, T7): fuentes sin toque > `agent_idle_days` (90 d default) se podan al Compact — una fuente del almacén se toca en cada pasada que la escanea; una fila vieja es de una fuente muerta (transcript eliminado) y su acumulado ya vive en las samples. El detalle VIVO dormido NO se poda: lo re-acota el cap global (consolidación FIFO, T2).
- `sync_outbox`: en hito 1 se llena con todo lo push-able y se recorta a los últimos 30 días no enviados (disco acotado); cuando exista la central, el push marca `sent_at` y la retención cambia a post-envío.
- `commands`: creada vacía; sin retención aplicable en hito 1.
- `PRAGMA incremental_vacuum` + `auto_vacuum=incremental`; WAL checkpoint periódico (60 s) **solo sobre el buffer propio de Scout** — nunca sobre las BD de los harnesses (§3.1).
- Tope de disco total configurable (default 200 MB): al superarlo, la compactación es agresiva y `doctor` lo reporta.

---

## 6. Agregador local y redacción

### 6.1 Qué se agrega

- El agregador mantiene **contadores en memoria por ventana** (tokens in/out, costo, tool calls, nº de eventos crudos, transiciones de estado) para evaluar los umbrales del contrato de estados (§1.5: WARNING por consumo sobre umbral; CRITICAL por presupuesto agotado).
- **Cada evaluación produce una muestra persistida** (`samples`): modelo, tokens, estado + motivo, `confidence`. Las series largas se materializan en `samples_rollup` (agregado HORARIO, v1.2, C5) antes de podar el crudo a 7 días (§5); el detalle fino posterior sale del push a la escala central.
- El ritmo de muestreo es dirigido por eventos (nueva actividad de fuente) con un tick de estado lento (default 60 s) para degradar OK→WARNING→CRITICAL por inactividad/liveness sin sondeo pesado.
- **Gotcha de la primera muestra post-instalación:** la primera medición de una sesión atribuye su acumulado histórico del buffer del harness a la ventana actual (baseline 0, mecánica C5); el número de la ventana queda inflado hasta 24 h de daemon corriendo.

### 6.2 Política de redacción (allowlist estricta + redactor de segunda barrera + hash local)

**El extractor solo puede emitir los campos declarados en `allow` del manifiesto.** Un campo no declarado en el JSON/fila se descarta sin entrar al modelo común. Todo pasa por `redact`, que aplica tres capas:

1. **Allowlist cerrada:** solo los campos de `allow` sobreviven. **Permitido:** agent_id/session_id nativo, id de harness/fuente, nombre del modelo, timestamps y duraciones, números (tokens, costo, contadores), estado + motivo, `confidence`, hash de schema, versión del harness.
2. **Hash local (v1.1):** los campos declarados en `hash: [...]` (rutas y `cwd` de proyecto) **nunca se persisten en claro** (v1.3, H4: en claude-code el insumo del hash es el `cwd` de las líneas, NUNCA el slug — slug con pérdida total/colisionable): `redact` los convierte a `project_hash` = HMAC-SHA256(valor, clave_local) truncado (hex 16 bytes). La correlación local se mantiene (mismo proyecto → mismo hash en `agents.project_hash`).
   - **Clave local:** 32 bytes generados con `crypto/rand` en el primer arranque del daemon; guardados en `<datadir>/hash.key` con permisos de solo-usuario (0600 en POSIX; ACL restrictiva en Windows). **La clave nunca viaja:** no está en el buffer, ni en logs, ni en `sync_outbox`, ni en backups del buffer. (Desviación documentada: el camino frío de `status` también genera `hash.key` en el primer uso — desviación de la regla "primer arranque del daemon", justificada por estabilidad de hashes entre corridas frías.)
   - **`meta.hash_key_id`** guarda solo una huella (SHA-256 de la clave, truncada) para detectar mismatch o rotación de clave: si `doctor` encuentra que la huella no corresponde a la clave vigente, reporta que los `project_hash` existentes dejaron de ser correlacionables (riesgo R8).
   - **Normalización de rutas — v1.7 (I5):** aplica a las CLAVES derivadas de rutas (`cursors.fuente`): separadores `/`, mayúsculas y formas cortas 8.3 de Windows se canonicalizan (`winpath.Normalize`) ANTES de hashear — dos variantes de la misma ruta producen la MISMA clave. Los VALORES hash-eados (`cwd`/`directory` → `project_hash`) conservan el valor que la fuente dio: normalizarlos cambiaría en bloque todos los `project_hash` históricos por una variación que la identidad v1 ya no puede producir (dos filas del mismo agente); el ruido de correlación que queda (misma carpeta escrita con otra mayúscula en un cwd distinto) es de presentación, no de identidad.
3. **Redactor de patrones (segunda barrera):** los strings que SÍ pasan la allowlist atraviesan un redactor de patrones (claves API `sk-…`, `mgf_…`, `Bearer …`, rutas con nombres de usuario domésticos, emails) que sustituye por `[redacted]` — misma intención que la regla R4 de ARCHITECTURE-FLEET.

**NUNCA se guarda (ni en buffer ni en logs ni en attrs):**
- Texto de mensajes/prompts/respuestas (contenido de transcript).
- Argumentos y resultados de tool calls (solo el conteo por tipo).
- Salidas de comandos, diffs o contenido de archivos (solo el hecho de que hubo file_change, sin paths de archivos individuales).
- **Rutas y slugs de proyecto en claro** (v1.1: sustituidos por `project_hash`).
- Rutas absolutas en claro en `cursors.fuente` o dentro de `agent_id` (v1.2, C4): la fuente se guarda como **ruta relativa al root vigilado con el slug de proyecto hasheado** — decisión justificada: estable entre reinicios, única dentro del root y depurable en `doctor` sin exponer nombres de proyectos; un hash completo de la ruta perdería la depurabilidad. El canario barre ESPECÍFICAMENTE `cursors` y `agent_id` (§9.2).
- **Líneas crudas del transcript en errores del parser** (v1.2, D1): vía habitual de fuga de contenido a logs. Un error de parseo registra offset/hash de posición, NUNCA la línea que falló; el canario incluye el caso específico (§9.2).
- Claves/creds/env de los harnesses (Scout jamás lee `~/.hermes/.env`, `settings.json` con secrets, ni nada similar — los manifiestos no declaran esas rutas).
- La clave de hash local o cualquier material derivado de ella que no sea el hash del campo declarado.
- Cualquier string libre proveniente del transcript que no esté en la allowlist.

**Pánico del daemon (v1.9, Encargo 6, S3):** un pánico no recuperado se registra en el log del sink y a stderr, y el proceso termina con exit 70 (no en silencio, no exit 2). POLÍTICA: se registra el MENSAJE del pánico + el stack REDUCIDO — solo las primeras 12 tramas, cada una reducida a `paquete.función` + `file:line`; los VALORES de argumentos del stack se descartan (el runtime los imprime como hex/direcciones: pueden referenciar contenido en memoria) y el home del usuario se redacta a `~`. El MENSAJE del pánico también se redacta (revisión v1.9: home → `~` + redactor de patrones — un panic value arbitrario con rutas o credenciales ya no va en claro; la política vive en `internal/paniclog`, compartida). El recover cubre TAMBIÉN los GOROUTINES de larga vida del daemon (consumeEvents, tickers de reconciliación/procesos/compactación/checkpoint): un pánico en un goroutine NO invoca los deferred de main, así que cada goroutine lleva su propio recover con el MISMO reporte y exit 70 (la política es compartida por construcción; el sink usado es el que el daemon ya tiene abierto). El stack de Go no lleva contenido de transcript, y el canario de privacidad (§9.2) barre el mismo archivo de log como segunda barrera. El log al sink es mejor esfuerzo (si el datadir no se resuelve, queda en stderr — jamás silencio total).

**EXCEPCIÓN SANCIONADA (v1.6, L1/L5): `agent_locations`.** La ruta del proyecto en claro vive SOLO en la tabla LOCAL-ONLY `agent_locations` (§5) y en la presentación local de la tabla de `status` — el usuario del host está viendo su propio disco. La política de arriba NO cambia: la tabla está FUERA de la tubería de sincronización; jamás entra a samples, attrs, sync_outbox, cursors, agents ni a los logs, y el canario §9.2 verifica ambos lados (secretos jamás dentro, ruta jamás fuera). La ruta NO viaja en el push futuro: si la central la quisiera, sería una decisión posterior con `path_policy`.

**Título de sesión LOCAL-ONLY (v1.19, AG-2): `agent_locations.title`.** El título real de sesión de Antigravity (resumen derivado del contenido) sigue la misma excepción sancionada que la ruta: se redacta por patrones al persistir, vive SOLO en `agent_locations.title` (fallback de etiqueta local solo si no hay proyecto) y NUNCA entra en `display_name`, samples, attrs, `sync_outbox`, export ni `--json` (el campo `AgentStatus.Title` es `json:"-"`). L3 se mantiene intacta: el título no es insumo del nombre legible compartible.

**Nombre de subagente LOCAL-ONLY (v1.19, AG-4): `agent_locations.subagent`.** El nombre real del subagente verificado (descriptor `role` del enlace padre→hijo, fallback `typeName`) sigue la MISMA excepción: se redacta por patrones al persistir (`locationsFromBrain`/`absorbBrain`), vive SOLO en `agent_locations.subagent`, se muestra SOLO en la tabla local de `status` como token de agente de `<sesión> · <subagente> - <id-corto>` y NUNCA entra en `display_name`, samples, attrs, `sync_outbox`, export ni `--json` (el campo `AgentStatus.Subagent` es `json:"-"`). Un hijo sin enlace verificado (raíz, colgante, ambiguo o malformado) jamás recibe nombre.

**Estado de dedup por filas (v1.10, T2): `dedup_sources`/`dedup_state`.** Las tablas nuevas son LOCAL-ONLY como `agent_locations`: fuera del contrato de sync (jamás en samples/attrs/outbox/cursors/export). Lo que contienen son datos allowlist (ids nativos de mensaje/sesión/agentes, contadores de tokens y tool calls, versión del harness) — nada de contenido ni rutas: **el CWD del estado jamás se persiste** (§6.2: viaja solo por redact; la tabla ni siquiera tiene columna para él). El canario §9.2 las barre contra los SECRETOS junto al resto del buffer.

**`paths.path_policy` (v1.6, L5) = `hash` (default) | `basename` | `clear`** en `config.toml` — gobierna SOLO la salida compartida (`export` hoy, push futuro después):
- `hash`: como hoy — el export no lleva rutas ni nombres de carpeta.
- `basename`: solo el nombre de la carpeta del proyecto (y `display_name`).
- `clear`: ruta completa (y `display_name`) — **ADVERTENCIA DE PRIVACIDAD**: el volcado pasa a llevar nombres de usuario/clientes/repos; cualquier destino del archivo los recibe en claro.
La política JAMÁS aplica a `status` local ni a `agent_locations` (por diseño). `doctor --privacy` reporta la política vigente sin imprimir ninguna ruta.

`doctor --privacy` imprime la allowlist vigente, los campos hasheados, la huella (`hash_key_id`) y una muestra de `attrs` para auditoría del usuario.
---

## 7. Contrato CLI (hito 1)

Binario único `scout`. Salida tabla por defecto, `--json` en todos los comandos (exit codes estables: 0 ok, 1 error, 2 uso incorrecto, 3 no instalado/parcial/UNKNOWN persistente, 70 pánico no recuperado — §6.2/S3).

`contract_version` en todo `--json` (paso 2, RF-0.11/RNF-08): todas las superficies de salida `--json` declaran `contract_version` con el valor `"1.0"` (la constante `cli.ContractVersion`, en `internal/cli/contract.go`), independiente del `schema_version` del buffer — no se lee del buffer, es aditiva al contrato de salida. Las 6 superficies y dónde va: (i) `status --json`: campo en `StatusView`, siempre presente (sin `omitempty`), también en el camino frío; (ii) `service status --json`: campo en `ServiceStatusView`; (iii) `doctor --json`: clave en el mapa que codifica `renderDoctor`; (iv) `install`/`uninstall --json`: clave en el mapa de `renderSteps`; (v) `export --json`: solo en la cabecera `kind="export"` (los registros de datos JSONL no la repiten; el contrato lo declara la cabecera, documentado en el campo de `exportRecord`); (vi) `status --live --json`: en cada evento `eventoVivo`, porque es un stream de líneas y cada una queda autodescriptiva. El campo va SIEMPRE presente (salvo `export`, que lo declara en su cabecera `kind="export"`), nombre exacto `contract_version`, valor `ContractVersion`. Política de versiones sobre el contrato de salida JSON: cambio aditivo (añadir una clave, sin cambiar el significado de ninguna existente ni eliminar) → MINOR; cambio de significado de una clave existente o eliminación → MAJOR.

Convención de exit codes entre comandos (paso 5): `doctor` solo sale 3 por FAIL de chequeos ACTIVOS; los UNKNOWN de lectura se reportan en `status` (asimetría intencional: la misma causa — daemon muerto — da `status` exit 3 y `doctor` exit 0/WARN).

```
scout status [--harness ID] [--json] [--with-paths] [--all]
    Resumen del host: para cada harness — instalado?, daemon vivo? (lockfile con PID, C2),
    "agentes" = SESIONES RAÍZ activas dentro de `status.active_window` (default 24 h, A3):
    las sesiones hijas (parent_id poblado = subagentes, D6) se muestran ANIDADAS bajo su padre y
    NO infla el conteo (X2: el inventario no suma las ~45/57 sesiones hijas); `--all` (o flag de
    config) muestra todas; el histórico completo queda para `export`,
    estado por el contrato §1.5 RE-evaluado en lectura (C1): edad de la última muestra y
    liveness del daemon → UNKNOWN `stale` / `daemon_not_running`; motivo y confidence por muestra,
    tokens y costo hoy (ventana configurable, default 24 h), último schema_drift si existe.
    Ubicación y nombre legible (v1.6, L2–L4): SESIÓN = '<carpeta-del-proyecto> <id-corto>'
    (p. ej. `mi-proyecto b3f5F`; fallback al id nativo sin agent_locations) y la columna
    críptica RAÍZ-hash se reemplaza por UBICACIÓN (ruta con `~` para el home; `(desconocida)`
    si la fuente no la dio — JAMÁS reconstruida desde el slug, R5). La tabla LOCAL puede
    mostrar la ruta en claro; `--json` NO lleva `working_directory` salvo con `--with-paths`
    (compartible por defecto: solo `display_name`, que es basename + id corto).
    Etiqueta de sesión (v1.20, decisión del owner 2026-12-31; opencode en todos los
    harness): '<proyecto> · <agente-o-subagente> - <id-corto>' (id corto SIEMPRE al
    final tras ' - '): el token de sesión es la CARPETA DEL PROYECTO; el título real
    (`agent_locations.title`, LOCAL-ONLY) es solo fallback si no hay proyecto conocido.
    El token de agente es el nombre del agente (v1.17) o el del subagente verificado
    (`agent_locations.subagent`: Antigravity descriptor role/typeName; Codex
    session_meta agent_role); sin token de agente → '<proyecto> - <id-corto>' (mismo
    formato que opencode: `managent · manager - v55Zi`). Título y subagente son
    LOCAL-ONLY y `--json`/export JAMÁS los llevan.
    Encargo 6 (v1.9, req 5): la cabecera añade, con el daemon caído, "lleva caída desde
    hace X (est.: última escritura del buffer)" — fuente: mtime más reciente de
    buffer.db/buffer.db-wal (límite SUPERIOR de la caída, D5) — y el estado de la
    supervisión: `supervisión: instalada (reinicio automático)` / `instalada SIN reinicio
    automático` / `no instalada (corre `scout install`)`. El sondeo de supervisión va
    UNA vez por invocación (el --live lo reutiliza entre ciclos: un subprocess por ciclo
    rompería el presupuesto §9.4). El `--json` añade las claves ADITIVAS
    `daemon.supervision` y `daemon.down_since_ms` (nada publicado cambia).
    Decisión del propietario ratificada 2026-12-06: `display_name` (carpeta + id corto) SÍ viaja
    en el `--json` por defecto — útil para scripts; el basename puede codificar contexto
    sensible (p. ej. 'cliente-acme') — documentado como sensible; el opt-in único `--with-paths`
    solo rige `working_directory` (jamás `display_name`, que no tiene flag propio).
    Presentación honesta de la tabla (v1.8, R4–R6): la columna de identidad se llama SESIÓN
    (lo que lista la tabla son SESIONES de harnesses — una sesión, una fila — no definiciones
    de agentes); CONF muestra la palabra completa `medido`/`estimado` (no `med`/`est`); y
    cuando la re-evaluación en lectura degrada una fila a UNKNOWN (daemon_not_running / stale),
    la tabla AÑADE — ATENUADO, en gris — el ÚLTIMO ESTADO CONOCIDO con su edad
    (`UNKNOWN (OK hace 20 h)`): información adicional (estado persistido + timestamp, ya
    presentes en la vista), NUNCA sustituto del estado — el estado sigue UNKNOWN con su
    motivo y el contrato §1.5 no cambia (la condición global del daemon caído va UNA VEZ
    en la cabecera). Con terminal medible la tabla se recorta a ese ancho (R3: ceden
    UBICACIÓN/MODELO/TOKENS/ÚLTIMA MUESTRA y al final SESIÓN; ESTADO/MOTIVO/CONF jamás);
    en pipe la fila va completa (sin consola conocida, sin tope). Con la celda compuesta
    atenuada (R6) el ancho mínimo del núcleo protegido sube: por debajo de ~65 columnas
    CONF puede recortarse (`medid`/`estim` — lineTrim, última defensa; la palabra completa
    vive en `--json`). Expectativa corregida en la revisión del Encargo 8: el mensaje del
    commit 9ebade7 afirmaba "CONF completos a 60" y el golden a 60 columnas es la salida
    real del código (no se altera a mano).
    Sin buffer previo: ejecuta un ciclo one-shot en-proceso antes de responder (camino frío, §13).

scout status --live [--interval 2s] [+ flags de status]
    Vista en vivo (v1.6, punto 4 del encargo del propietario): REFRESCA la MISMA vista de
    status cada `--interval` (default 2 s; mínimo 500 ms — los valores menores se RECALCAN
    con aviso, decisión documentada: el tope es lo que protege, no un error). Refresco
    LOCAL: sin red, sin loopback, sin teclado (post-hito) — LECTOR puro del buffer. En
    cada ciclo la conexión readonly se ABRE, LEE y CIERRA (req 7, D5): jamás sostenida
    entre ciclos — los checkpoints PASSIVE del WAL del daemon (60 s) no quedan bloqueados
    (tests de reposo y WAL acotado, §9.3).
    Con terminal: PANTALLA ALTERNA (alternate screen buffer; elección documentada: el
    contenido del usuario queda intacto durante y después) con refresco por ciclo
    cursor-home + clear-below (\x1b[H + \x1b[0J) — JAMÁS limpieza de pantalla entera.
    Repintado correcto (v1.8, R1–R3): cada línea del frame va seguida de \x1b[K (borrar
    hasta el fin de la línea — una línea nueva más corta deja la cola de la anterior en
    pantalla) y el frame JAMÁS excede la altura de la terminal: se presupuesta contra el
    viewport medido EN CADA CICLO (GetConsoleScreenBufferInfo de x/sys/windows en Windows;
    TIOCGWINSZ con syscall en POSIX, sin cgo; sin consola medible: 120×24) — un frame más
    alto haría SCROLL y el residuo saldría del alcance del clear-below del ciclo siguiente.
    Con más filas de agentes que las que caben: primeras N y contador honesto
    `… +N filas más — agranda la terminal o filtra con --harness/--estado/--agent` (sin
    paginación posible: el --live no tiene teclado y el scroll está prohibido
    por el residuo). El fin de línea del frame es CRLF explícito (un \n suelto NO vuelve a
    la columna 0 en xterm/Windows Terminal/iTerm2 bajo VT — el frame saldría en diagonal y
    el pie quedaría pegado a otras líneas). Cada fila de la tabla se RECORTA al ancho
    medido (regla de cedencia R3; la medición ignora los ANSI); el pie va SIEMPRE en su
    propia línea, precedido de una en blanco.
    Al salir (Ctrl+C/SIGTERM incluido) la terminal se RESTAURA en las 3 plataformas:
    cursor visible, buffer primario y en Windows el modo de consola guardado al entrar
    (el MISMO mecanismo VT del punto 2: SetConsoleMode/ENABLE_VIRTUAL_TERMINAL_PROCESSING).
    Sin terminal (pipe) o con --json: UNA línea por CAMBIO (delta), no por tick — JSONL
    con --json. El delta es del CONTRATO §1.5 (estado+motivo) y de la salud del daemon;
    los agentes que entran/salen de la ventana activa no son transiciones.
    En pantalla: filas cambiadas RESALTADAS (solo con color — colorEnabled, punto 2) y
    registro de eventos alimentado por las DELTAS entre ciclos (todo in-memory, req 8:
    el --live jamás escribe al buffer ni al datadir; máx 8 líneas, más reciente arriba:
    'hace 4 s: ses_db… pasó a WARNING'). Cabecera con la salud del daemon (SaludDaemon/
    TextoCabecera del punto 1, sondeada FRESCA en cada ciclo): el daemon que cae entre
    refrescos se anuncia en el ciclo siguiente; si la lectura falla se REDIBUJAN los
    últimos datos con su edad (la tabla del último refresco exitoso permanece en
    pantalla — el frame pasa lv.prev — con el aviso de la falla y la edad ENCIMA;
    en el primer ciclo, sin datos previos, solo cabecera + aviso). Respeta --color, --with-paths, --json, --harness,
    --estado, --agent, --window y --all de status. Sin buffer: error claro pidiendo
    `scout watch` — el --live NUNCA ejecuta el barrido frío (es lectora pura).

scout doctor [--json] [--privacy]
    Chequeos activos: rutas por OS resueltas o no, permisos de lectura efectivos (incl.
    los tres archivos .db/-wal/-shm de las BD de harness, D2),
    harnesses detectados y shape observado vs hashes de fixtures (A1),
    manifiestos cargados + verify pendientes, lock/liveness del daemon (C2 — con la caída
    estimada, Encargo 6) y frescura de muestras (C1), SUPERVISIÓN (check nuevo, v1.9:
    instalada con reinicio automático o no — con daemon previo y sin supervisión es WARN
    accionable), salud del buffer (WAL, tamaño, retención), presupuesto de recursos
    (RSS/CPU del propio proceso), privacidad (--privacy: allowlist, campos hasheados,
    huella hash_key_id), schema_drifts recientes, correspondencia de la clave de hash (R8),
    límites del watcher (RLIMIT_NOFILE, hot set, §2.5) y disponibilidad de la asociación
    proceso↔sesión por cwd (A2: si no está disponible, qué se pierde).
    Exit 3 si hay pendientes de verificación críticos o UNKNOWN sin resolver.

scout service status [--json]     (v1.9, Encargo 6 — el ÚNICO comando nuevo)
    Consulta la SUPERVISIÓN del daemon (la instala `install`, la quita `uninstall` — NADA
    se duplica): ¿hay supervisión instalada con reinicio automático? Windows: la tarea
    programada del USUARIO con repaso de repetición (+ RestartOnFailure); Linux: la unidad
    systemd --user con Restart=on-failure; macOS: el plist con KeepAlive. ¿Está vivo el
    daemon? Sondeo del lock (C2, el MISMO que status/doctor). Si cayó, desde cuánto
    (estimado por la ÚLTIMA ESCRITURA del buffer — límite superior honesto, D5). Tabla con
    estados doctor + --json {supervision, daemon, down_since_ms}. Exit 0 informativo (el
    estado de la supervisión es diagnóstico, no un fallo del comando).

scout export [--format jsonl] [--since 24h] [--out PATH] [--json]
    Volcado local del buffer/sync_outbox (solo-métricas ya redactadas y hasheadas) a un
    archivo, para consumo externo o como base del push futuro a la central (post-hito).
    Sin red: escribe al disco indicado, nada más. Rutas (v1.6, L5): el export no lleva
    rutas por defecto (`paths.path_policy = hash`, como hoy — decisión 2026-12-06: omite
    AMBOS, `working_directory` y `display_name`); `basename` → solo la carpeta del proyecto
    (y `display_name`); `clear` → ruta completa (con advertencia de privacidad).
```

Semántica residente vs one-shot:
- **Residente** (`scout watch`) posee el archivo de lock `<datadir>/daemon.lock` (`flock`/`LockFileEx`, PID dentro; C2: jamás bloqueo SQLite); escribe buffer; emite log a stderr (archivo de log rotado en datadir, post-hito). Al recibir señal (SIGINT/SIGTERM en POSIX, CTRL+C/CTRL_CLOSE en Windows) cierra limpio y libera el lock. Como servicio del usuario (§1.4): `systemd --user` / LaunchAgent / tarea programada por usuario en Windows, siempre headless.
- **One-shot** (`watch --once` y el barrido implícito de `status` sin buffer) toma el mismo lock brevemente; si el daemon lo tiene, `status` simplemente lee (no barrido).
- Ningún comando accede a red. `--config` apunta a `~/.config/scout/config.toml` (D8): rutas extra de harnesses, `active_threshold`, umbrales del contrato de estados, `stale_after` (C1), `status.active_window` (A3), `watcher.hot_window` (C3), intervalos de muestreo/reconciliación, topes de recursos y retención, `privacy.allowlist_extra: []` (solo puede RESTRINGIR más, nunca ampliar).

---

## 8. Estructura de módulos Go y build

### 8.1 Layout del repo

```
scout/
├── cmd/
│   └── scout/              # main.go: wiring de cobra + version embed
├── internal/
│   ├── cli/                     # comandos status/doctor/export/watch (cobra), render tabla/json
│   ├── config/                  # carga TOML + defaults + validación
│   ├── paths/                   # resolución de rutas por OS (datadir, configdir, hash.key, expansión env)
│   ├── discovery/               # detección de harnesses: roots de manifiesto + process sampler
│   ├── harness/
│   │   ├── manifest/            # manifiesto consolidado (§3.1), carga embed + manifests.d, validación
│   │   ├── parse/               # estrategias builtin: jsonl_line_schema, sqlite_table_scan, json_dir_scan
│   │   ├── model/               # estados (§1.5), confidence, modelo común tipado
│   │   └── exec/                # interface ExecutableAdapter (DISEÑADA, sin implementación)
│   ├── watcher/                 # fsnotify por DIRECTORIO + hot set (§2.5) + reconciliación lenta
│   ├── redact/                  # allowlist + hash local (hash.key) + redactor de patrones (R4-like)
│   ├── agentloc/                # v1.6: nombre legible + ubicación (helpers puros; agent_locations LOCAL-ONLY)
│   ├── aggregate/               # contadores en memoria → samples con estado y confidence
│   ├── store/                   # buffer SQLite (esquema consolidado §5, WAL, outbox, retención)
│   ├── resbudget/               # auto-medición RSS/CPU + líneas base para TestResourceBudget
│   └── daemon/                  # ciclo residente: señales, lock, orquestación del pipeline
├── manifests/                   # (embebidos) — duplicados en internal/harness/manifests vía go:embed
├── testdata/
│   └── fixtures/<harness>/<version>/...   # §9.1
├── docs/DESIGN.md
├── .goreleaser.yaml
├── Makefile                     # build, test, test-contract, test-budget, fixtures-verify
└── go.mod
```

### 8.2 Dependencias externas (todas permisivas, sin cgo)

| Dependencia | Uso | Justificación / trade-off |
|---|---|---|
| `modernc.org/sqlite` | buffer | puro-Go → `CGO_ENABLED=0` y cross-compile trivial (D1). Con: binario +~10 MB y compilación lenta. |
| `github.com/fsnotify/fsnotify` | eventos FS por directorio | API única sobre inotify/kqueue/RDCW; madura. Con: en macOS es kqueue por-directorio y abre un descriptor por archivo (FSEvents descartado: requiere cgo, incompatible con CGO_ENABLED=0) → hot set + reconciliación cubren (§2.5, D2/R3). |
| `github.com/shirou/gopsutil/v4` | proceso sampler | abstrae /proc, sysctl, Toolhelp32; puro-Go. Con: superficie algo mayor que código a mano; aceptada por portabilidad. |
| `github.com/spf13/cobra` | CLI | estándar de facto; ayuda/flags/subcomandos. |
| `github.com/BurntSushi/toml` | config de usuario | simple y estable; config de usuario editable a mano. |
| `gopkg.in/yaml.v3` | manifiestos | manifiestos son artefactos de ingeniería; YAML da comentarios y anidación legible. |
| `go.uber.org/zap` (o `log/slog`) | logging | structured logging a stderr; `slog` (stdlib) si se quiere cero deps extra — decisión de implementación, no de diseño. |

Sin HTTP servers, sin gRPC, sin SDKs de vendors: la superficie de dependencias es deliberadamente mínima porque el binario no habla con nadie.

### 8.3 Build estático multi-OS

- `CGO_ENABLED=0` siempre; `-trimpath -ldflags "-s -w -X main.version=..."` (versión inyectada en build; `scout version`).
- Matriz GOOS/GOARCH (vía `goreleaser`): `windows/amd64`, `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64` (windows/arm64 opcional). Binarios singulares `scout_<os>_<arch>[.exe]`, sin empaquetado instalador en hito 1 (post-hito: MSI/PKG/deb según demanda).
- macOS: binario sin firmar en hito 1; **notarización/firma post-hito** (Gatekeeper advertirá al primer run — riesgo documentado R6).
- Reproducibilidad: lockfile de dependencias, build en CI, checksums publicados por release.
---

## 9. Estrategia de tests

### 9.1 Fixtures de sesiones reales por harness y versión

- `testdata/fixtures/<harness>/<version>/` contiene: transcript JSONL de claude-code — la captura REAL de 2.1.347 (mock Anthropic, 2026-12-15) en `testdata/fixtures/claude-code/2.1.347-capture/` (formato de sesión tal como lo escribe Claude Code; el mock solo fija el texto del modelo; sin secretos ni datos personales) junto a los fixtures documentales derivados de análisis/fuentes verificadas (el host de desarrollo NO tiene claude-code instalado: esos fixtures quedan `schema_unverified` hasta captura real, ORD) — incluyendo los casos H1 (N líneas `assistant` del mismo turno con el mismo `usage` → dedup por `message.id`) y H2 (`<session-uuid>/subagents/agent-<agentId>.jsonl`), dumps SQLite de `opencode.db` **REALES del host (v1.4, O2/O5: generaciones 1.2.24→2.4.3; tablas v1 congeladas + v2 vivas con el caso O3 de no-unir; incluye `kv` con JSON de 14 MB y `part.data` con textos 14k+ para el parseo quirúrgico; **caso G2 (v1.5): `-wal` SIN `-shm` (más el normal con ambos) para fijar el comportamiento ante harness cerrado**)** y de `state.db` de hermes — **incluyendo un caso con `-wal` y `-shm` reales sobre BD viva (D2)** —, árboles `storage/` legacy, y un `manifest-expected.json` con las muestras (estado + confidence) que la extracción debe producir (golden).
- **Procedimiento de captura:** un script (post-hito o manual documentado) corre contra instalaciones reales: copia los archivos de sesión a `testdata/` y reescribe strings sensibles con el redactor (los fixtures NUNCA contienen contenido real: al ser métricas-only, son naturalmente seguros).
- Los fixtures son la fuente de verdad de los `[A VERIFICAR]`: un manifiesto `verify: pending` pasa a verificado cuando un fixture real de la versión instalada valida la extracción completa. Hasta entonces (v1.17): el harness deriva el **estado real** de los datos mecánicamente verificados (columnas críticas presentes + lectura sana) y la brecha de certificación es **información de auditoría** — `schema_observations` registra el hash observado y `doctor` reporta "format not certified". La regla antigua (UNKNOWN `schema_unverified` hasta captura) está RETIRADA: un formato no certificado no es una lectura no confiable, y el usuario no puede accionar un hash.
- Detección de rotura por cambio de formato del harness (§9.5, v1.17): el gate mecánico es la PRESENCIA de las columnas críticas (sqlite: `PRAGMA table_info` + plan del manifiesto; jsonl: tasa de líneas no reconocidas > umbral) → estado UNKNOWN con motivo `schema_drift`, visible en `status`/`doctor`. Los hashes de `schema_observations` son la bitácora de certificación (fixture verificada vs shape observado), NO un gate de estado.

### 9.2 Tests de extracción (contrato por harness)

- Golden tests: fixture → pipeline completo (manifest load → parser → redact → aggregate) → compara contra `manifest-expected.json`. Corren en todos los OS (los fixtures son datos, no binarios).
- Tests de parser tolerante: línea corrupta / campo faltante / entry type desconocido → `unknown_lines` + muestras UNKNOWN, nunca crash ni pérdida silenciosa de lo ya extraído.
- **Prueba canario de privacidad (v1.1):** los fixtures llevan **secretos falsos sembrados deliberadamente** (tokens con formato realista `sk-…`/`mgf_…`, rutas personales, emails, texto de prompt) en sitios inesperados (attrs, nombres de archivo, columnas `data` de SQLite). El canario verifica que **NUNCA aparecen** en el buffer (`agents`, `samples`, `cursors`, `sync_outbox`, `schema_observations`) **ni en los logs del proceso** (barrido de la DB y del log capturado por los patrones sembrados). El canario corre en cada golden test y en CI por OS; es la barrera que se construye ANTES de cualquier parser (§12, orden 2). **Barrido específico (v1.2, C4):** además del barrido general, el canario barre `cursors` (columna `fuente`) y el campo `agent_id`, donde una ruta con slug de proyecto podría colarse. **Ampliación (v1.5, C3):** sembrar secretos falsos en `credential.value` y en el campo `password` de `service.json` de los fixtures opencode — el canario cubre los puntos exactos que la realidad reveló; la regla de carga rechaza cualquier manifiesto que los referencie (§3.1 m).
- **Caso canario de errores del parser (v1.2, D1):** fixture con una línea malformada que contiene un secreto sembrado y hace fallar el parseo → aserción de que el secreto NO aparece en ningún log del proceso: los errores de parser registran offset/hash de posición, jamás la línea cruda (§6.2).
- **Caso canario opencode (v1.4, O5):** fixture con `kv` (JSON de 14 MB) y `part.data` (textos 14k+) sembrados con secretos falsos → aserción de que la proyección quirúrgica los excluye del buffer y de los logs (jamás `SELECT *`; las claves fuera de `json_keys` no existen para el parser).
- **Test de regresión v1/v2 (v1.5, C4):** fixture con ambos mundos (tablas congeladas `session`/`message`/`part` + v2) → contar sesiones y verificar que NO se duplican (solo v2 se lee).
- **Título LOCAL-ONLY v1.19 (AG-2):** el título se redacta por patrones antes de persistir (`locationsFromBrain`/`absorbBrain`) y vive SOLO en `agent_locations.title`; tests de parser/store/cli verifican que `status --json` (con o sin `--with-paths`) no contiene el título ni una clave `title` y que la tabla local usa `<proyecto> · <agente-o-subagente> - <id-corto>` (el título solo como fallback sin proyecto).
- **Definiciones codex v1.20:** `sources.toml` siembra fuentes `codex` (`~/.codex/agents`, `.codex/agents`, `~/.codex/skills`, `.codex/skills`); `TestScanCodexLayout` verifica el agente TOML (`name` como identidad; `developer_instructions` nunca se almacena) y la skill `SKILL.md`, con dedupe del path compartido `.agents/skills`.
- **Definiciones antigravity v1.19:** `sources.toml` siembra las fuentes `antigravity` (proyecto `.agents/agents`, `.agents/skills`, `.agents/plugins`; global `~/.gemini/config/agents`, `~/.gemini/config/skills`, `~/.agents/skills`, `~/.gemini/config/plugins`); el scanner reconoce `<nombre>.md` y `<nombre>/agent.md` (un nivel) usando `name` del frontmatter para agente/skill, y recorre contenedores `plugins` un nivel dentro de cada `<plugin>/agents|skills` (skills nombradas `<plugin>:<skill>`). Tests `TestScanAntigravityLayout`, `TestScanAntigravityPlugins` y `TestScanAntigravityProjectPlugins` cubren las convenciones verificadas en Dondo y en el plugin global `code-review-kit`.
- **codex v1.20 (CX-1..CX-5):** fixture `codex/0.180.0-rollout/` (rollout real-shape + `state_5.sqlite` sintético): golden (tokens 100/50/10, turns=1, tool_calls=0, modelo, cwd, título LOCAL-ONLY, estado `turno_succeeded`, hash `ed3ed915…`); subagentes (padre→hijo verificado, colgante → raíz SIN nombre, nombre rol/nick no proyectado en samples); estados de turno (éxito/fallo/abierto/sin eventos); borde (tool calls contadas sin proyectar contenido, drift por tipos desconocidos, `.jsonl.zst` omitido, `archived_sessions`, duplicados colapsados al más reciente).
- **Estado antigravity v1.19 (AG-5):** test de parser sobre raíces temporales verifica la derivación honesta desde el último paso real: `PLANNER_RESPONSE` `DONE` sin `tool_calls` → `OK`/`turno_succeeded` (aunque sea antiguo); `PLANNER_RESPONSE` con `tool_calls` pendientes, paso de herramienta, `USER_INPUT` sin respuesta o status no `DONE` → NO `turno_succeeded` (reciente → `actividad_reciente`; antiguo → `historica`). El fixture `1.0.0-subagents/` termina el transcript del hijo con una respuesta final completada (`turno_succeeded`) mientras el padre sigue terminando en un paso de herramienta (`historica`).
- **Subagentes antigravity v1.19 (AG-4):** fixture `antigravity/1.0.0-subagents/` verifica el enlace padre→hijo por `.system_generated/subagents/<hijo>.json` (`conversationId`), que el hijo conserva su identidad/muestra propias y `ParentAgentID`/attrs `parent_agent_id`, y que el nombre LOCAL-ONLY del descriptor (`role`, fallback `typeName`) viaja SOLO en el resultado del archivo (`Subagent`) hacia `agent_locations.subagent` — jamás en samples/attrs; tests de casos límite cubren enlace colgante, auto-referencia, JSON malformado, reclamación duplicada del mismo padre (un reclamo, nombre del primer no vacío) y reclamación conflictiva de dos padres (→ raíz SIN nombre). Tests de store/cli verifican la preservación del upsert, la etiqueta `<sesión> · <subagente> - <id-corto>` en la tabla local y que `status --json` (con o sin `--with-paths`) no contiene el nombre ni una clave `subagent`.
- **Canario v1.6 (L1/L6, punto 3):** `agent_locations` entra en el barrido de SECRETOS (via `ContractTables`: bytes crudos + volcado de TODAS las tablas + logs — un secreto en la tabla nueva también es fuga). La ruta sembrada se inserta en `agent_locations` como EXCEPCIÓN SANCIONADA y el canario verifica los DOS lados: (a) la ruta SÍ está en la tabla (el canario no es vacuo para la excepción) y (b) la ruta NO aparece en samples/attrs/sync_outbox/cursors/agents ni en el log; los barridos de ruta excluyen explícitamente las filas de `agent_locations` (sancionado, §6.2). Aceptación adicional por comando: `status` (tabla) SÍ puede mostrar la ruta; `status --json` la omite salvo `--with-paths`; el export por defecto (`path_policy = hash`) no lleva rutas (tests por valor hash/basename/clear).

### 9.3 Tests de contrato por OS

- Tabla de rutas esperadas por OS × harness (§2.4) ejecutada como test parametrizado: resuelve rutas con env sintético (`USERPROFILE`, `XDG_DATA_HOME`, `HOME`) y verifica la expansión.
- Tests de watcher por OS: generar árbol de fixtures, escribir/apendar/truncar/renombrar archivos dentro de los directorios vigilados, aserción de que el pipeline produce los mismos resultados por la vía de eventos y por la vía de reconciliación (equivalencia eventos ↔ poll).
- Test de coexistencia: daemon escribiendo + CLI leyendo concurrentemente (WAL, sin `SQLITE_BUSY` no resuelto); test de lectura de SQLite ajeno en WAL (§3.1) con el "harness" escribiendo concurrentemente.
- **Reglas de lectura como TESTS (v1.5, G1):** la estrategia `sqlite_table_scan` lleva tests propios por OS: apertura `mode=ro` (nunca rw), `-shm`/`-wal` accesibles en BD viva, `immutable=1` rechazado sobre BD viva, y prohibición de copiar el `.db` sin su `-wal` (snapshot que pierde datos — O7). Fallan si se violan: no son notas de diseño.
- **kill -9 REAL a mitad de barrido (v1.10, T6):** `TestKill9AMitadDeBarridoGrande` (`internal/cli`) compila el binario REAL, lo lanza sobre un fixture sintético de escala media y lo mata con `taskkill /F` (Windows) o `SIGKILL` (POSIX) cuando el buffer ya tiene filas en `samples` pero menos que el total del fixture — señal OBSERVABLE de "a mitad del primer ciclo", sin sleeps de timing. El reinicio debe converger a la ejecución SIN interrupción: mismas fuentes (cursores normalizados), mismos agentes y mismos totales del rollup, sin filas duplicadas ni huecos. La interrupción añade una muestra del ciclo siguiente (delta 0) solo a los agentes ya persistidos: el test aserta ese número exacto (1 o 2) y que el acumulado final por agente sea idéntico. Medido: 20/200 muestras antes del kill, 200 agentes/200 cursores y rollup idéntico tras reiniciar (220 muestras, +20 con delta 0).
- **Matriz de CI: SIEMPRE las tres plataformas (windows/darwin/linux)** (GitHub Actions: `windows-latest`, `macos-latest`, `ubuntu-latest`). **Linux y macOS son los objetivos principales** del daemon: ahí se prioriza la optimización de rutas del FS (inotify/kqueue) y la integración de servicio (`systemd --user` / LaunchAgent). **Windows queda como entorno de desarrollo interactivo verificado.** La distinción "objetivos principales" define dónde va el esfuerzo de optimización e integración, no qué plataformas se testean. CI mac/linux es la condición para cerrar los `[A VERIFICAR]` de rutas, TCC/permisos en macOS y watchers kqueue/inotify.
- **Nota honesta (v1.3, ORD):** la afirmación "Windows = entorno de desarrollo interactivo verificado" se sostiene para opencode (sesiones reales en el host, `~/.local/share/opencode`, primer parser verificable al 100 % contra datos reales) y, con la matización de que el backend de la captura es un **mock** Anthropic (no un modelo real), también para claude-code 2.1.347 (captura real verificada 2026-12-15; `subagents/`, `tool_use`/`tool_result` y `resume` siguen documentales). El host de desarrollo no tiene claude-code instalado; la captura se obtuvo vía mock y su formato es el que escribe Claude Code.
- **Verificación obligatoria en el runner de macOS (v1.2, C3):** test del watcher con 1000 sesiones (fixture) que fuerza el caso del límite de descriptores: aserción de que (a) el arranque sube `RLIMIT_NOFILE` (soft→hard) o degrada explícitamente al hot set con warning, (b) no hay fallos EMFILE silenciosos, (c) el hot set promueve/degrada directorios según actividad. Punto marcado como inseguro explícitamente por el propietario: no puede darse por verde sin ejecutarse en el runner de macOS.

### 9.4 Test del presupuesto de recursos (RSS/CPU → test automático, v1.1)

- `resbudget` mide: RSS del propio proceso (Windows: `GetProcessMemoryInfo` vía gopsutil; macOS: `ru_maxrss`; Linux: VmHWM de /proc) y CPU (delta de tiempo de CPU / tiempo de pared).
- **Aserciones con márgenes RELATIVOS (v1.1):** el test mide primero una **línea base en el MISMO runner** (ejecución de referencia del propio binario: `doctor --once` sobre árbol vacío, mismo runtime, misma máquina) y las aserciones primarias son relativas a esa base:
  1. Arranque `watch --once` sobre árbol sintético grande (generador: 50 proyectos × 20 sesiones × 2000 líneas JSONL + SQLite sintéticos) → aserción relativa: RSS pico ≤ línea_base × margen (default 1.25, en config), duración razonable (< 60 s).
  2. Modo residente con tormenta de eventos (generador escribe durante 120 s a ritmo alto): muestreo RSS/CPU cada 1 s → aserciones relativas: RSS pico ≤ 1.25 × base; CPU promedio ≤ base + margen (config).
  3. Ventana de reposo de 60 s sin eventos: aserción relativa de CPU casi nula (≤ base + margen mínimo) y RSS estable (sin fuga: delta de RSS < 5 MB entre inicio y fin).
- **Topes duros como red de seguridad (config, no hardcoded):** además del margen relativo, el test verifica los topes absolutos configurables que actúan como cap de seguridad — defaults del propietario: **RSS pico < 50 MB, CPU < 1 % en reposo, < 3 % bajo tormenta**. Un runner anómalo (baseline débil) no puede ocultar una regresión absoluta: el cap duro la atrapa (riesgo R9). El cap de tormenta se subió de 2.0 % a 3.0 % (decisión del propietario, 19-dic-2026): el camino de eventos está optimizado a fondo (debounce de ventana de silencio final + max-wait 60 s, file-id NTFS en una syscall desde el handle ya abierto, caché de cursores en memoria, solo-fuentes-cambiadas, sin transacción si nada que escribir), pero el trabajo inherente de la tormenta —~2000 aperturas de archivo (1000 archivos cambiados × 2 flushes de max-wait en 120 s)— más el minifilter de Windows Defender cobrando tiempo-kernel al daemon en el runner de CI de windows sitúa la tormenta en ~2.3 % en windows-CI (ubuntu 0.67 %, windows local 1.8 %). La meta de 2.0 % (fijada desde la medición en linux) no contemplaba ese entorno. El valor del margen relativo (0.50 pts) NO cambia; el cap absoluto sigue siendo la red de seguridad contra regresiones desbocadas (R9). El umbral de línea base débil (`CPUBaseWeakPercent`, por debajo del cual el chequeo relativo se salta y manda el cap absoluto) se subió de 0.05 % a 0.30 % (decisión del propietario, 20-dic-2026): la línea base de reposo es cercana a cero en las tres plataformas (ubuntu/windows ~0.00 %, macOS varía 0.08–0.18 % porque el muestreo de procesos en darwin cuesta ~18 ms por tick de 15 s) y el trabajo inherente de la tormenta (las aperturas de archivo) excede cualquier margen relativo pequeño, de modo que con base cercana a cero el relativo se salta y gobierna el cap absoluto. 0.30 % cubre la variabilidad observada de macOS con margen. Esto alinea macOS (antes no-weak y por eso la tormenta relativa fallaba) con ubuntu/windows, donde el relativo ya se salta; los capes absolutos (3 % tormenta / 1 % reposo) siguen siendo la red de seguridad (R9).
- **DOS capes de RSS con nombre distinto (v1.10, T4):** el cap residente de **50 MB (`resbudget.rss_max_mb`) NO se toca** — aplica a reposo, tormenta, ciclos y pico global. El arranque `watch --once` en FRÍO (un proceso que escanea el árbol completo una vez y muere) tiene cap PROPIO: **`resbudget.rss_once_max_mb = 46`**, fijado con el pico one-shot MEDIDO a escala completa del generador §9.4 (50×20×2000, 594.1 MB) con el almacén por filas: **42.6–43.1 MB** (windows/amd64, 8-dic-2026, 3 corridas); 46 MB sobre el peor 43.1 da ~6.7 % de margen para GC/runner. El escenario A aserta contra su cap; la aserción DUAL (margen relativo + cap) sigue intacta en todos los escenarios. En las mismas corridas: tormenta 31.4–32.2 MB, RSS mínima de las ventanas 2..N del escenario D en 38.9–42.0 MB (extremos de 3 corridas; delta por corrida 1.1–3.1 MB; la primera ventana se descarta: mide arranque, no estado estacionario), pico global 42.6–43.1 MB — todos bajo 50. Los números son del runner que midió: cambian entre runners, el test los registra en el log de CI.
- **Test de escalado 1/10 vs 1/5 (v1.10, T5):** `TestEscaladoPicoAcotado` corre el one-shot a 1/10 y 1/5 del árbol §9.4 en el MISMO runner (con calentamiento descartado: la primera ejecución paga el ejecutable en el working set) y aserta `pico(1/5) ≤ pico(1/10) + 10 MB`. Cada corrida medida parte de un datadir limpio (cursor a 0): con los cursores persistidos el one-shot no re-lee (1.ª pasada 4.52 s, siguientes 0.63 s) y el pico medido era arranque + contabilidad, no el escaneo. Medido con datadir limpio: 1/10 (100 sesiones, 5.9 MB) → 22.7 MB; 1/5 (200 sesiones, 23.8 MB) → 29.1–30.0 MB; delta +6.3–7.6 MB. El margen de 10 MB es ~1.3× el delta observado y menor que la mitad del árbol duplicado (23.8 MB): si el pico creciera con el input (volver a materializar el estado de dedup en memoria), el test salta. Corre como paso propio en `ci.yml` (job `test`).
- Todos los márgenes y capes viven en `config.toml` de test (política ajustable); el test falla si el binario excede.

### 9.5 Detección de rotura de formato (drift)

- `schema_observations` + fixture-suite: el test `TestFixtureCoverage` exige que todo hash de schema observado en CI contra fixtures de versiones soportadas exista en la suite; un fixture nuevo sin golden falla el test hasta que se escriba el expected.
- `status`/`doctor` exponen el último drift con: harness, fuente, hash nuevo, % de líneas desconocidas, fecha, y el estado UNKNOWN resultante (§1.5). Es el contrato de "el harness cambió y Scout lo sabe antes que el usuario".
---

## 10. Decisiones (ADR breves) y riesgos

### 10.1 ADRs

| ADR | Decisión | Alternativa | Por qué |
|---|---|---|---|
| ADR-0001 | Binario único estático, CGO=0, `modernc.org/sqlite` | mattn/go-sqlite3 | cross-compile de matriz completa sin toolchain C por OS; write-light no nota la diferencia de rendimiento. |
| ADR-0002 | CLI sin servidor: lee SQLite WAL | localhost gRPC/REST | cero superficie de red — sin red ni siquiera loopback (S7); un solo escritor; simplifica one-shot. Migrable a servidor local sin cambiar el buffer. |
| ADR-0003 | Liveness primaria = actividad de transcript; procesos = corroboración | procesos como verdad | nombres/firmas de proceso varían por versión y OS; el transcript creciente es version-independiente. |
| ADR-0004 | Adaptadores declarativos con 3 estrategias builtin; exec (WASM/subproc) diseñado pero fuera | scripting embebido | scripting rompe estático puro-Go o añade runtime; 3 estrategias cubren lo observado. Interface ejecutable ya reservada (`exec: null`). |
| ADR-0005 | Sin receptor OTLP en hito 1 (aunque claude-code lo emite) | consumir OTel local | receptor implica socket de red (prohibido) o shared-memory custom (complejo); los transcripts ya contienen lo mismo que `disk_scrape`. OTLP queda para la escala central. |
| ADR-0006 | Métricas-only sin excepciones; allowlist cerrada en manifiesto | modo `--verbose-contenido` opt-in | el contenido obliga a decisiones de privacidad y retención que no se quieren en hito 1; el S6a de managent ya marca el camino (metrics_only). |
| ADR-0007 | Manifiestos embebidos + `manifests.d` override | solo embebidos | permite parchear una versión nueva de un harness sin recompilar, mientras llega el release; el override es revisable en `doctor`. |
| ADR-0008 | Contrato de estados con UNKNOWN como estado de primera clase | UNKNOWN como error interno | la honestidad sobre lo no medible (formato desconocido, fuente ilegible, versión sin fixture) es más útil que fallar o inventar datos; el estado con motivo viaja hasta la central futura. |
| ADR-0009 | Hash local (HMAC con clave en `hash.key`) para rutas/slugs de proyecto | rutas en claro / hash sin clave | la correlación local (mismo proyecto → mismo hash) con irreversibilidad externa (HMAC con clave que nunca sale del host) equilibra utilidad y privacidad. |
| ADR-0010 | Watcher por directorios (unidad estable), cursor por fuente | watcher por archivos | los transcripts rotan/cambian de nombre; vigilar el directorio sobrevive a las rotaciones y simplifica la reconciliación. |
| ADR-0011 | Daemon por usuario como servicio headless (systemd --user / LaunchAgent / tarea programada); sin servicios del sistema elevados | servicio del sistema (elevación) | el alcance es todo el usuario-local; elevación rompería el principio de mínimos permisos y complicaría el binario. Linux/macOS objetivos principales; Windows entorno de desarrollo interactivo. |

### 10.2 Riesgos del hito

| Riesgo | Impacto | Mitigación |
|---|---|---|
| R1 — Rutas/formatos cambian entre versiones de harness (opencode JSON→SQLite v1.2; claude-code entries; hermes state.db) | Alto: datos incompletos o cero | manifiestos versionados (`versions`), dual-source con prioridad, fixtures por versión, UNKNOWN visible en doctor/status, overrides en `manifests.d` como parche rápido. |
| R2 — Permisos de lectura de perfiles (Windows: archivos con lock por el harness o AV/EDR; macOS: TCC sobre `~`) | Medio: fuentes inaccesibles | apertura con `FILE_SHARE_READ` y reintento corto; errores de acceso → estado UNKNOWN con motivo `source_unreadable` (no fallo silencioso); doctor lo reporta; reconciliación reintenta. |
| R3 (actualizado v1.2) — Límites de descriptores en macOS: sin cgo el backend de fsnotify es **kqueue** (FSEvents DESCARTADO: requiere cgo), y kqueue abre un descriptor POR ARCHIVO dentro de los directorios vigilados — vigilar directorios NO evita ese costo; con el RLIMIT_NOFILE por defecto de macOS (soft 256) y ~1000 sesiones el watcher falla por EMFILE. | Alto en macOS | (a) subir RLIMIT_NOFILE al arrancar (soft→hard; si el hard limit no alcanza: hot set más agresivo + warning permanente en `doctor`, nunca EMFILE silencioso); (b) **hot set**: vigilar solo proyectos con actividad reciente (§2.5) y cubrir el resto con la reconciliación lenta; (c) verificación obligatoria en el runner de macOS de CI con fixture de 1000 sesiones (§9.3). |
| R4 — Coexistencia daemon/CLI sobre SQLite | Bajo | WAL + busy_timeout; lock a nivel de SO sobre archivo de lock con PID (C2: jamás bloqueo SQLite); CLI readonly. |
| R5 (actualizado v1.3, H4) — Slug de proyecto de claude-code con PÉRDIDA TOTAL: sustituye todo carácter no alfanumérico por `-` (y si excede 200 chars trunca + hash base-36): un `-` del nombre es indistinguible de un separador y dos rutas distintas pueden colisionar en el mismo slug. | Medio (si se usara el slug) | NORMA: `project_hash` desde el `cwd` de las líneas (nunca desde el slug); cursor/`agent_id` por archivo (session-uuid); el slug solo sirve para localizar el directorio. |
| R6 — macOS sin firmar → Gatekeeper | Bajo (UX) | documentado; firma/notarización post-hito (§10.3). |
| R7 — Costo no presente en alguna fuente (hermes/opencode) | Bajo | `cost_source: none` explícito + costo estimable a posteriori vía `model_prices` cuando exista la central (patrón §2.3 de managent); `confidence: estimated` lo declara. |
| **R8 (nuevo v1.1) — Pérdida o rotación de la clave de hash local** (datadir corrupto, reinstalación, borrado de `hash.key`) | Medio: los `project_hash` existentes dejan de correlacionar — el mismo proyecto aparece como proyecto distinto y la continuidad histórica se rompe; **irreversible por diseño** (la clave nunca sale del host, no hay forma de reconstruir hashes viejos sin la clave). | (a) la clave vive en `<datadir>/hash.key` con permisos de solo-usuario; se documenta su respaldo opcional (copia segura fuera del buffer); (b) `meta.hash_key_id` (huella) permite a `doctor` detectar el mismatch y reportarlo; (c) ante rotación consciente, se marca el corte en `samples` (attrs `hash_key_rotated: true`) para que la central futura no cruce series de claves distintas; (d) el canario de privacidad verifica que la clave nunca aparece en buffer/logs. |
| **R9 (nuevo v1.1) — Márgenes relativos del resbudget pueden ocular regresiones si la línea base del runner es débil** (runner lento con baseline alta, o rápido con baseline baja). | Bajo: presupuesto "cumple" en un runner y falla en otro sin señal clara. | aserción dual: margen relativo (primario) + capes duros absolutos configurables (defaults 50 MB / 1 % / 3 %) que actúan de red de seguridad; la línea base se registra en el log de CI para comparabilidad entre runs. |
| **R10 (nuevo v1.1) — Leer SQLite ajeno en WAL** (opencode.db/state.db en uso por el harness; reemplazo/eliminación de la BD a mitad de lectura). | Bajo: lecturas fallidas intermitentes. | solo-lectura por URI `mode=ro` + `busy_timeout`; sin checkpoints forzados ni escrituras (§3.1); WAL garantiza lectura concurrente sin bloquear al harness; error capturado → UNKNOWN con motivo `source_unreadable` + reintento diferido por reconciliación. Confirmado en la práctica (v1.4, O7): abrir solo el `.db` da un snapshot que pierde hasta el WAL completo (17 MB activos en el host); con `-wal`/`-shm` huérfanos los datos quedan "atrás en el tiempo" hasta un checkpoint externo — comportamiento documentado, NUNCA checkpoint forzado por Scout. |
| R11 (nuevo v1.2) — El hot set difiere la detección de actividad en directorios fríos: un proyecto no vigilado solo se descubre en la reconciliación (default 60 s) → muestras y estados nuevos pueden retrasarse hasta ese intervalo. | Bajo/Medio en árboles grandes | promoción inmediata al hot set al detectar actividad en la reconciliación; ventanas del contrato de estados lo bastante holgadas; el criterio del camino frío (§13) se mide con esta latencia incluida. |
| R12 (nuevo v1.2, A2) — Asociación proceso↔sesión NO garantizada: procesos `node`/`python` genéricos; sin `cwd` accesible, el CRITICAL por sesión degrada a corroboración por harness (se pierde "murió la sesión X" y solo se detecta "murió el harness"). | Medio | degradación EXPLÍCITA: `doctor` reporta la disponibilidad de la asociación y qué se pierde; CRITICAL por sesión solo con enlace verificado y `confidence: measured`, nunca `estimated`. |
| **R13 (nuevo v1.3, H6) — Robustez del parser JSONL de claude-code:** líneas gigantes normales (cientos de KB/MB con contenido completo), BOM inicial y CRLF/LF, última línea truncada por append concurrente, archivos non-transcript compartiendo el directorio del slug, subagentes ausentes silenciosamente. | Medio (memoria/latencia si se parseara mal; subestimación silenciosa de trabajo si se ignora `subagents/`) | (a) parseo streaming por offset, jamás el archivo entero; redacción por campos, nunca sobre la línea cruda (D1); (b) BOM + CRLF/LF tolerados sin romper offsets; (c) última línea truncada → re-parseo en la próxima reconciliación; (d) filtro `*.jsonl` nombre-uuid, resto tolerado sin alarmar; (e) ausencia de subagentes es dato, no fallo (H2). |
| **R14 (nuevo v1.4, O3/O5) — Doble mundo v1/v2 y doble conteo de tokens:** las tablas v1 (`session`/`message`/`part`) quedan CONGELADAS con ids `ses_` que también existen como filas v2 → unir v1+v2 produce duplicados; y los tokens por sesión ya vienen agregados en columnas de `session_v2` → si el parser además suma `session_message.data.tokens`, DOBLE-cuenta. | Alto (métricas infladas 2x o duplicadas) | (a) leer SOLO tablas v2 (regla del parser, O3); (b) fuente de tokens/costo = columnas de `session_v2` como PRIMARY; `session_message` solo serie temporal por mensaje (no agregable); (c) golden tests con fixture del host que validen los totales contra las columnas agregadas. |
| **R15 (nuevo v1.4, O1) — Descubrimiento frágil del binario y del puerto en Windows:** opencode NO está en PATH (CLI embebida de la desktop app en `%APPDATA%\ai.opencode.desktop\cli\<version>\opencode-cli.exe`; versiones que rotan) y el puerto de `serve` es DINÁMICO. | Bajo (la FS es la verdad; la corroboración es best-effort) | corroboración por patrón de proceso (`opencode-cli.exe`/`OpenCode.exe`/`opencode-pty.exe`) tolerante a versiones; puerto solo desde la cmdline del proceso o de tablas del SISTEMA leídas SIN conectar (netstat: SÍ — lee tablas del SO; conectarse al puerto: NO — X1/S11); jamás asumir 4096; si el puerto solo se puede conocer conectando → queda fuera y la FS es la única verdad (mtime de `opencode.db`/`-wal`). |
| **R16 (nuevo v1.5, C2) — Dependencia de JSON1 en el driver puro-Go:** el diseño fuerte (`json_extract` dentro de la SQL; contenido jamás en memoria) depende de que `modernc.org/sqlite` exponga las funciones JSON de SQLite — **[A VERIFICAR]** (compilación de la amalgamation con JSON1 habilitado / disponibilidad en runtime). | Medio: sin JSON1 se cae al plan B (proyección de columnas + parseo quirúrgico en Go de solo `data` — lo ya especificado), con coste de memoria mayor pero permitido. | check automático en CI (test de `json_extract` sobre fixture); el manifiesto declara `json_extract_fallback: surgical`; fail-safe: plan B es el comportamiento por defecto HASTA confirmar el check — el diseño no depende de él sin verificarlo. |

### 10.3 Explícitamente postpuesto (hito 1 fuera)

- Push a central (ingesta OTLP, ClickHouse, multi-inquilino, `sync_outbox` → envío real).
- Canal de comandos: pausar/reanudar, cambiar modelo, desplegar/spawn (la tabla `commands` queda reservada y vacía).
- Capa ejecutable de adapters (WASM wazero / subproceso) — `exec` reservado, interface definida, sin implementación.
- UI web embebida / TUI en vivo (la CLI de hito 1 es snapshot, no streaming).
- Ingesta de OTel de claude-code (ADR-0005).
- Instaladores gráficos y **servicios del sistema con elevación** (Windows Service / daemon root): el daemon corre como servicio del usuario (systemd --user / LaunchAgent / tarea programada por usuario), siempre sin elevación.
- Firma/notarización de binarios.
- Multi-usuario / permisos finos sobre el buffer (hito 1: buffer privado del usuario dueño del home).

---

## 11. Integración futura con managent (protocolo de flota §3.2)

El diseño del buffer anticipa el mapeo **sin implementarlo** (ningún campo obliga a managent hoy):

| Buffer Scout | managent fleet (ARCHITECTURE-FLEET §3.2) | Nota |
|---|---|---|
| `meta.install_uid` + `meta.host_id` + `meta.schema_version` | `fleet_instances.instance_uid` / `fleet_hosts` / versionado del daemon | estables por instalación; sobreviven reinicios; el push futuro declara el schema que emite. |
| fila de `agents` (agent_id estable, harness, version, project_hash, capabilities en attrs) | `fleet_hosts` + `fleet_instances` (register) | register es upsert por instance_uid con bind token↔instancia (S4): el daemon tendrá un token `mgf_…` pineado a su host; se guardará cifrado en el buffer (post-hito, decisión propia con ADR). |
| `samples` (tokens, estado con motivo, confidence, attrs ≤ 8 KB) | `heartbeat.metrics_delta {runs, tokens_in, tokens_out, cost_usd}` + spans espejo | ya nacen dentro del límite S6a de payload y de la regla metrics_only: el push futuro **no necesita redactar de nuevo**; los estados WARNING/CRITICAL → `fleet_events` (type `instance.status`). |
| `sync_outbox` (payloads truncados a 8 KB) | envío real (post-hito) | el push agrega, no reenvía crudo (rate-limits: register 5/min, heartbeat 10/min, runs 60/min). |
| `cursors`, `schema_observations` | sin mapeo | internos del host; no viajan. |
| UNKNOWN/`schema_drift` | `fleet_events` | la central gana visibilidad de roturas de formato de la flota. |

Diferencias conscientes que el push futuro deberá resolver (anotadas, no diseñadas aquí): (a) la central exige `agent_slug`/agente conocido — Scout solo sabe harness+`project_hash`; el mapeo a slugs de managent es una decisión de ese hito (el hash local permite al usuario, y solo a él, revelar en su instancia de managent qué proyecto es cada hash); (b) rate-limits por endpoint de la central frente al volumen crudo del buffer → el push agregará; (c) bind localhost S7: Scout no escucha nada, con lo cual cumple por diseño; el push será cliente HTTP saliente único, cfg opt-in.

---

## 12. Plan de construcción (orden y paquetes de trabajo)

| # | Unidad de trabajo | Paquetes | Notas |
|---|---|---|---|
| 1 | Contrato de estados (con UNKNOWN) y esquema consolidado | `internal/harness/model`, `internal/store` | definir OK/WARNING/CRITICAL/UNKNOWN + `confidence` y el DDL de §5 **antes** de cualquier extractor. |
| 2 | `redact` (allowlist + hash local) y prueba canario de privacidad — **ANTES de cualquier parser** | `internal/redact`, `internal/paths` (hash.key) | nada entra al buffer sin pasar por redact; el canario fija la barrera desde el día 1. |
| 3 | **Primer parser: opencode** | `internal/harness/{parse,manifest}` (sqlite_table_scan), `testdata/fixtures/opencode` | **v1.3, ORD:** el host Windows tiene sesiones reales de opencode (`~/.local/share/opencode`) → verificable al 100 % contra datos reales (v1.4: manifiesto REAL basado en O1–O5, no placeholder); claude-code NO está instalado aquí (v1.5: secuencia CONFIRMADA — opencode → claude-code, ambos construidos en el hito). |
| 4 | watcher (por directorios) + aggregate + store | `internal/{watcher,aggregate,store}` | pipeline residente completo (D9, §6; incluye `samples_rollup`, C5). |
| 5 | `scout status` y `doctor` | `internal/cli`, `internal/paths` | criterio de éxito medible (§13); doctor incluye verificación de hash_key_id (R8). |
| 6 | resbudget (márgenes relativos) y CI en las tres plataformas | `internal/resbudget`, CI windows/darwin/linux | la matriz de CI testea SIEMPRE las 3 plataformas (§9.3); Linux/macOS objetivos principales de optimización e integración de servicio. |
| 7 | **Segundo parser: claude-code** | `internal/harness/parse` (jsonl_line_schema), `testdata/fixtures/claude-code` | **v1.5, ORD:** VERIFICADO con captura real 2.1.347 (mock Anthropic, 2026-12-15) — `testdata/fixtures/claude-code/2.1.347-capture/` y hash registrado en `daemon.KnownSchemaHashes`; 8 tipos nuevos en `known_discarded`; nota honesta en `doctor`. Incluye dedup de `usage` (H1), subagentes `subagents/` (H2) y robustez del parser (H6); C1: fieldmaps como listas ordenadas de candidatos. Siguen documentales: `subagents/`, `tool_use`/`tool_result` y `resume`. |
- **hermes queda para el siguiente hito del propietario:** el MVP se decidió con 3 harnesses, pero el plan prioriza opencode → claude-code; hermes entra después de que los dos primeros funcionen (especificado en §2.3 y §3.3 desde ya).

---

## 13. Criterio de éxito

> "Scout status muestra agentes reales de los harnesses seleccionados en menos de un segundo, dentro del presupuesto de recursos, en las tres plataformas windows, mac y linux."
La cita original se cumple **en el camino caliente**; el criterio se formula con dos caminos (v1.2, A4):
- **Camino caliente (criterio de éxito):** buffer disponible con daemon vivo (o daemon muerto pero buffer y liveness verificados) → `status` responde leyendo el buffer: **< 1 s**, dentro del presupuesto de recursos, en las tres plataformas windows, mac y linux.
- **Camino frío (objetivo, NO garantía):** `status` sin buffer previo ejecuta el barrido one-shot en-proceso → **objetivo < 30 s con un árbol de hasta 1000 sesiones**; depende del tamaño del árbol, del hot set (§2.5) y de la latencia de reconciliación (R11); se mide en CI por OS.
