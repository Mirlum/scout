# Scout — Guía de producto y plan estratégico

| | |
|---|---|
| **Versión** | 1.4 (estado al corte 2026-12-31: ~2 semanas de pruebas internas, Etapa 0 vigente; base para los criterios de aceptación) |
| **Fecha** | 31 de diciembre de 2026 |
| **Audiencia** | Analistas funcionales, producto e ingeniería |
| **Propósito** | Ser la referencia única de visión, alcance y reglas del producto, para que el equipo funcional redacte los criterios de aceptación de cada requisito |
| **Qué NO contiene** | Criterios de aceptación. Contiene requisitos, reglas, estados y preguntas guía; los criterios los redacta el equipo funcional (ver sección 17) |

---

## 0. Cómo usar este documento

1. Lea las secciones 1 a 7 completas: definen qué es el producto, quién lo usa, qué objetos maneja y qué reglas no se pueden romper.
2. En la sección 8, cada etapa tiene una tabla de **requisitos funcionales (RF)**. Cada RF debe terminar con uno o más criterios de aceptación escritos por usted.
3. Las secciones 9 a 16 fijan los límites: requisitos no funcionales, métricas, validación con usuarios, condiciones de parada, riesgos, competencia y decisiones.
4. La sección 17 explica cómo redactar los criterios y trae ejemplos y una plantilla de trazabilidad.

### Qué lugar ocupa este documento

Esta guía es la **fuente de verdad del producto**: qué se construye, para quién, por qué, en qué orden y con qué límites. Convive con otros artefactos y hay una jerarquía clara:

| Artefacto | Responde | Qué manda si hay conflicto |
|---|---|---|
| **Esta guía** | Qué, para quién, por qué, en qué orden y con qué límites | Alcance, prioridades y reglas `RN` |
| **Diseño técnico** (`DESIGN.md` y los ADR) | Cómo se construye | Detalles de implementación; no puede contradecir una regla `RN` |
| **Criterios de aceptación** (derivados de esta guía) | Cómo se verifica que algo está terminado | Si un requisito se considera cumplido |
| **Registro de evidencia de usuarios** (sección 11) | Qué se ha aprendido de personas reales | Cualquier `[HIPÓTESIS]`: si la evidencia la contradice, se cambia la guía |

Si dos artefactos se contradicen, el conflicto se resuelve **en la guía** antes de seguir; no se decide dentro del código.

### Ruta de lectura para quien se incorpora

1. **Primer día (unos 30 minutos):** secciones 1, 4 y 5.
2. **Antes de tocar algo:** la etapa vigente de la sección 8 y los casos transversales de la 17.4. Etapa vigente hoy: **Etapa 0** y carril de validación.
3. **Antes de proponer algo nuevo:** secciones 1.5 (regla anti-desvío), 12 y 16.

### Gobierno de este documento

- Vive en el repositorio (carpeta `docs/`), versionado, con responsable **Mirlum Tools**.
- Los cambios se proponen con motivo y se anotan en el historial (18.3).
- Cada dos semanas, tras la síntesis de validación (11.4), se revisa: toda `[HIPÓTESIS]` se confirma, se corrige o se elimina, y se actualiza la etapa vigente.
- Una decisión tomada de palabra y no escrita aquí no existe: se anota en la sección 15.

### Convenciones

**Etiquetas de certeza** (se usan en todo el documento):

| Etiqueta | Significado |
|---|---|
| `[HECHO]` | Verificable en fuentes públicas o en el producto |
| `[REPORTADO]` | Afirmado por el equipo técnico; no verificado de forma independiente |
| `[HIPÓTESIS]` | Creencia razonable que hay que validar con usuarios |
| `[DECISIÓN]` | Acordada; cambiarla exige una decisión explícita |
| `[PENDIENTE]` | Falta decidir o verificar |

**Prioridad:** **Debe** (sin esto la etapa no se cierra), **Debería** (aporta valor; puede diferirse con justificación), **Podría** (opcional).

**Identificadores:** `RF-n.nn` requisito funcional de la etapa n; `RN-nn` regla no negociable; `RNF-nn` requisito no funcional; `V-nn` actividad de validación con usuarios. Los identificadores no se reutilizan ni se renumeran; los huecos son intencionales.

---

## 1. Visión y posicionamiento

### 1.1 Definición

> **Scout es el espacio de trabajo para crear, descubrir y administrar agentes de IA, sin importar el harness, el modelo o la máquina donde se ejecuten.**

Un **harness** es el entorno que ejecuta el bucle de un agente (por ejemplo Claude Code, OpenCode, Codex, Hermes, Antigravity).

**Alcance de la promesa:** la neutralidad se demuestra adaptador por adaptador. Scout solo afirma compatibilidad con lo que tiene capacidades verificadas (sección 7). La portabilidad universal no es una promesa del producto ni de su comunicación comercial (`RN-14`).

### 1.2 El problema

Una persona que trabaja con agentes de IA tiene hoy sus agentes, skills, herramientas y configuraciones repartidos en carpetas ocultas de cada herramienta. No puede responder con facilidad: ¿qué agentes tengo?, ¿qué modelo y qué herramientas usa cada uno?, ¿cuánto consumen?, ¿qué pasa si se me acaba la cuota de un proveedor?, ¿cómo retiro un agente sin dejar residuos? `[HIPÓTESIS]` (a validar con la cohorte de usuarios, sección 11).

### 1.3 Qué es y qué no es

| Scout es | Scout no es |
|---|---|
| Un inventario único de agentes, skills, herramientas y modelos, con sus relaciones | Otro panel de trazas o de tokens (ese mercado está ocupado) |
| Un lugar desde el que se crea, ejecuta, mueve y retira un agente | Un framework para programar agentes |
| Neutral entre harnesses, modelos y proveedores | Una plataforma de chat o de entrega al usuario final |
| Local primero; una central solo cuando exista demanda | Una plataforma empresarial desde el primer día |

### 1.4 Secuencia de valor `[DECISIÓN]`

| Etapa de valor | Por qué el usuario vuelve |
|---|---|
| **Crear** (puerta de entrada) | Construye sus agentes desde un lugar común |
| **Descubrir** | Encuentra en un inventario todo lo que ya tenía |
| **Reutilizar** | No reconstruye skills ni configuraciones |
| **Administrar** | Controla el ciclo de vida y puede cambiar de modelo o harness |
| **Gobernar** | Equipos y organizaciones aplican políticas, presupuestos y auditoría |

### 1.5 Regla anti-desvío (`RN-00`)

Toda función propuesta debe responder dos preguntas antes de entrar a un hito:

1. ¿Ayuda a **ver, crear, mover o retirar** una pieza del inventario?
2. ¿Qué usuario concreto tiene el problema, cómo lo resuelve hoy y con qué frecuencia?

Si no se pueden responder, la función no entra.

---

## 2. Usuarios

| Persona | Quién es | Dolor principal | Etapa en que se atiende |
|---|---|---|---|
| **Alex, el Builder multi-harness** (primaria) | Desarrollador, vibecoder o fundador técnico que usa 2 o más harnesses, modelos y claves | No sabe cuántos agentes tiene; configuración dispersa; cuota que se agota sin aviso; cambiar de herramienta implica reconfigurar todo | 0 a 3 |
| **Dana, la Tech Lead / Platform** (secundaria) | Responsable de un equipo de 10 a 200 personas | No ve qué agentes corren en laptops y servidores; gasto impredecible; sin estándares compartidos de skills | 4 |
| **Sam, Seguridad / FinOps** (terciaria) | Comprador económico en empresa | Agentes no autorizados; servidores MCP con permisos excesivos; sin auditoría ni control de costos | 5 |
| **Marta, la Operadora de negocio** (posterior) | Responsable de área sin perfil técnico que quiere “un equipo de marketing” | No quiere elegir harnesses | Fuera del alcance actual |

**Mercado inicial `[DECISIÓN]`:** desarrolladores individuales que usan varios harnesses; ese es el perfil prioritario, pero la cohorte admite excepciones (por ejemplo, quien usa un solo harness y demuestra un problema fuerte de creación y organización). La adopción es de abajo hacia arriba: el individuo instala, el equipo adopta, la organización paga.

---

## 3. Punto de partida: Hito 1

El Hito 1 entregó la base de **descubrimiento y observación local**. Es la mitad “descubierto” del inventario, no el producto completo.

| Capacidad | Estado | Certeza |
|---|---|---|
| Daemon por usuario, binario único, sin red ni privilegios elevados | Construido | `[REPORTADO]` |
| Parser de OpenCode (SQLite) | Verificado con datos reales del equipo de desarrollo | `[REPORTADO]` |
| Parser de Claude Code (JSONL) | Verificado con captura real 2.1.347 (2026-12-15), mock Anthropic; subagents/tool_result/resume documentales | `[REPORTADO]` |
| Antigravity (JSONL brain transcript) | Real-shape verificado contra el host (2026-12-30); título/ubicación desde `agyhub_summaries_proto.pb` (LOCAL-ONLY) y modelo desde `conversations/<uuid>.db` cuando existe (`.pb` opaco → UNKNOWN); subagentes y nombre LOCAL-ONLY; estados reales de turno; cost_source: none | `[REPORTADO]` |
| Codex (JSONL rollout, `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` + `archived_sessions/`) | Real-shape verificado con el binario real 0.180.0 en contenedor (2026-12-31; NVIDIA NIM + mock local para la forma): tokens `thread_token_usage`, modelo `turn_context`, estados `task_started`/`task_complete`, subagentes `parent_thread_id`+`agent_role` (LOCAL-ONLY), título LOCAL-ONLY desde `state_5.sqlite`; `.jsonl.zst` omitido; cost_source: none; hash `ed3ed915…` en `KnownSchemaHashes` | `[REPORTADO]` |
| Descubrimiento de definiciones (agentes/skills) | `sources.toml` + secciones AGENTS/SKILLS (v1.18–v1.20): opencode/claude-code/antigravity y codex (agentes TOML `.codex/agents`, skills `.codex/skills`/`.agents/skills`); solo frontmatter/TOML metadata + huella HMAC, nunca el cuerpo; rutas LOCAL-ONLY | `[REPORTADO]` |
| Hermes | No existe; pospuesto | `[DECISIÓN]` |
| Comandos `status`, `status --live`, `doctor`, `export` | Construidos | `[REPORTADO]` |
| Contrato `--json` con `contract_version` | Implementado en las 6 superficies de salida JSON, independiente del `schema_version` del buffer (2026-12-14) | `[REPORTADO]` |
| `install` / `uninstall` / supervisión del daemon | Construidos y usados en Windows (el `uninstall` desde el propio binario se corrigió el 2026-12-14) | `[REPORTADO]` |
| Prueba “canario” de privacidad y prueba de presupuesto de recursos | Definidas; CI **ejecutada y verde** en las 3 plataformas (2026-12-20) | `[REPORTADO]` |
| Umbrales de consumo (RF-0.10) | Configurables y desactivados por defecto; motivos budget_warning/budget_exhausted; claves tokens_warn/tokens_critical/cost_warn_usd/cost_critical_usd (2026-12-15) | `[REPORTADO]` |

**Limitaciones conocidas del Hito 1:**

- Las mediciones de rendimiento se tomaron en **Windows** y ahora también en **CI de las 3 plataformas** (gate de presupuesto `TestResourceBudget` a escala completa: tormenta/reposo/one-shot por plataforma, 2026-12-20). Cambian entre runners; el test los registra en el log de CI (R9).
- La matriz de CI de tres plataformas **se ha ejecutado contra el repositorio remoto y está verde** (windows/ubuntu/macos + `matrix-binaries`, 2026-12-20) — `RF-0.01` cumplido.
- **No hay release descargable**: hoy se necesita Go para compilar.
- El nombre `scout` se comprobó libre en GitHub (usuario/org y repo), PyPI y npm el 2026-12-12; no es una búsqueda de marca. Revisar de nuevo antes de publicar (`RF-0.04`).
- Defectos observados en el uso real (daemon caído sin aviso, sesión duplicada, restos de repintado, sesiones con 0 tokens) se asignaron a cinco encargos de corrección (5, 6, 7, 8 y 9). **Re-verificados el 2026-12-15**: suite dirigida de los encargos — 90 tests en `daemon`/`aggregate`/`store`/`agentloc`/`winpath` + 22 en `cli` (incluidos `TestCursorAvanzaEnLaMismaTxQueLasMuestras`, los 5+4 de lock/supervisión, los 4 de identidad, el repintado del `--live` y `TestKill9AMitadDeBarridoGrande`), 0 fallos; y la suite completa `go test -p 1 ./... -count=1` verde. De los items externos del cierre, **la CI en 3 plataformas (verde 2026-12-20) y la captura real de Claude Code (2.1.347) están hechas**; el soak de una semana y el release siguen pendientes.
- `uninstall` corrido desde el binario instalado ya no falla en Windows (antes: "Access is denied"): aparta la imagen en ejecución con rename y borra el residuo en el siguiente `install`/`uninstall` (medido el 2026-12-14, con prueba de mutación).
- **Codex (2026-12-31)**: el fixture certificado (`ed3ed915…`) cubre el camino de mensajes del rollout; las tool calls se cuentan pero el hash debe recertificarse con una captura real que incluya herramientas. Los rollouts comprimidos `.jsonl.zst` se omiten honestamente. En el contenedor de pruebas, NVIDIA NIM traduce `responses`→`chat`: `web_search` va desactivado (solo acepta function tools).
- **Etiqueta de sesión (v1.20, decisión del owner 2026-12-31)**: la tabla local usa en todos los harness la convención de opencode `<proyecto> · <agente-o-subagente> - <id-corto>`; el título LOCAL-ONLY queda solo como fallback cuando no hay proyecto conocido.
- **Estado de pruebas (corte 2026-12-31)**: ~2 semanas de pruebas internas (desde 2026-12-15) con CI verde en 3 plataformas, Antigravity y Codex verificados; **carril de validación con usuarios externos aún no iniciado** (0 fichas de cohorte), release descargable y soak de una semana pendientes.

---

## 4. Reglas no negociables

Estas reglas condicionan cualquier criterio de aceptación. Si un criterio las contradice, el criterio está mal.

| ID | Regla | Implicación para los criterios |
|---|---|---|
| `RN-01` | **Local primero.** El producto funciona completo sin central ni conexión. | Todo criterio de etapas 0 a 3 debe poder probarse sin red. |
| `RN-02` | **Observar y actuar están separados.** El daemon solo lee. Las operaciones de escritura (crear, modificar, retirar) viven en un componente aparte, explícito y con confirmación. | Ningún criterio de observación puede implicar escritura en datos de un harness. |
| `RN-03` | **Privacidad por diseño.** El contenido de las conversaciones nunca entra al almacenamiento. Rutas y nombres de proyecto se guardan solo como hash hacia fuera. La ruta en claro vive únicamente en una tabla local y se muestra solo localmente. Excepción ratificada: `display_name` (basename del proyecto + id corto) viaja en el `--json` por defecto; es sensible y **nunca** es la ruta completa. | Todo criterio de exportación o reporte debe incluir “no aparece contenido ni ruta en claro”; si menciona `display_name`, debe declararlo como dato sensible. |
| `RN-04` | **Nunca credenciales.** Se inventarían nombres y presencia de proveedores, modelos y servidores MCP; jamás valores de claves, tokens ni variables de entorno. | Casos de prueba con secretos falsos sembrados. |
| `RN-05` | **Respetar los términos de cada proveedor.** Las claves de API y los modelos locales se pueden gobernar. Una suscripción de consumo no se puede trasladar a un harness de terceros. | Los flujos de migración y de presupuesto distinguen el mecanismo de autenticación. Ver sección 4.1. |
| `RN-06` | **Honestidad del dato.** Un estado sin motivo no es válido. “No sé” se dice como `UNKNOWN` con motivo. Cada dato indica si es **medido** o **estimado**. Una capacidad solo se marca como soportada si la operación completa está probada. | Todo criterio de estado incluye motivo y confianza. |
| `RN-07` | **Estándares abiertos.** Skills en formato Agent Skills, herramientas vía MCP, trazas vía OpenTelemetry cuando aporte valor. | No inventar formatos propios sin justificarlo. |
| `RN-08` | **Operaciones remotas tipadas.** Una central nunca envía comandos arbitrarios: solo operaciones de una lista cerrada, autenticadas, auditadas y rechazables por política local. | Aplica desde la etapa 5. |
| `RN-09` | **Identidad estable.** Un agente conserva su identidad aunque cambie de ruta, versión de harness, modelo o máquina. | Casos de reinicio y de actualización de versión. |
| `RN-10` | **Una integración a la vez.** No se añade un harness nuevo hasta que el anterior funcione de extremo a extremo. | Alcance de cada etapa. |
| `RN-11` | **Sin evidencia no se construye.** Pasar de etapa exige cumplir su criterio de salida con usuarios externos. | Los criterios de salida de la sección 8 son obligatorios. |
| `RN-12` | **Cero entrada de red por defecto.** El producto no abre puertos de escucha. Cualquier comunicación con una central es saliente y opt-in. | Verificación de que no hay sockets en escucha. |
| `RN-13` | **Nunca destruir trabajo del usuario.** Un archivo cuyo contenido difiere de la huella registrada al crearlo no se borra de forma automática: la operación se detiene y pide una decisión explícita. | Casos de retiro con archivos modificados a mano. |
| `RN-14` | **No prometer portabilidad universal.** La compatibilidad se declara y se demuestra adaptador por adaptador, según la matriz de capacidades. | Ningún texto de producto afirma más de lo verificado. |

### 4.1 Límites contractuales de las suscripciones `[HECHO]` (verificar vigencia)

Las condiciones de Anthropic prohíben usar los tokens OAuth de cuentas Free, Pro o Max en otros productos o servicios; las herramientas de terceros deben autenticarse con claves de API. La prensa especializada reportó además bloqueos técnicos desde enero de 2026 y cambios de facturación en abril de 2026. Los términos pueden haber cambiado: revisar la documentación vigente antes de cada decisión de producto relacionada.

**Consecuencia para el producto:** migrar un agente a otro **modelo o proveedor con clave de API** es viable. Trasladar el uso de una **suscripción** a otro harness no lo es. La herramienta debe decirlo con claridad, y la cuota de una suscripción solo se puede **observar y estimar**, no controlar.

---

## 5. Modelo de dominio

### 5.1 Objetos

| Objeto | Qué es | Atributos clave |
|---|---|---|
| **Host** | Máquina donde corre el daemon (laptop, servidor, VM, contenedor) | Identificador de host, sistema operativo |
| **Harness** | Entorno que ejecuta agentes | Nombre, versión, ubicación de datos, capacidades declaradas |
| **Modelo / Proveedor** | Motor de razonamiento y quién lo sirve | Nombre, proveedor, mecanismo de autenticación (API / suscripción / local) |
| **Agente** | Definición de un rol: instrucciones, skills, herramientas, modelo | Identificador estable, nombre, origen, dueño, proyecto, estado de ciclo de vida |
| **Plantilla** | Agente reutilizable sin instanciar | Nombre, versión, parámetros |
| **Despliegue** | Un agente instalado en un harness de un host | Agente, harness, host, modelo, manifiesto de lo instalado |
| **Sesión** | Una ejecución observada | Despliegue o agente, inicio, última actividad, tokens, costo, estado de salud |
| **Skill** | Carpeta de conocimiento procedimental reutilizable (formato abierto Agent Skills) | Nombre, versión, dependencias |
| **Herramienta / Servidor MCP** | Capacidad externa que usa el agente | Nombre, transporte, alcance (lectura / escritura) |
| **Equipo** | Conjunto de agentes con un propósito común | Miembros, roles |

> **Nota de arquitectura:** una abstracción genérica de “recurso” es una posibilidad futura, no un requisito. Se modelan los objetos de esta tabla tal cual y se generaliza solo cuando un nuevo tipo de objeto lo justifique.

### 5.2 Relaciones

```
Equipo ──agrupa──► Agente ──se instancia en──► Despliegue ──corre en──► Harness ──en──► Host
                      │                              │
                      ├── usa ──► Modelo / Proveedor ├── produce ──► Sesión (puede tener sesiones hijas)
                      ├── tiene ──► Skill
                      └── llama ──► Herramienta / Servidor MCP
```

Esta red de relaciones es la ventaja del producto: permite preguntas de **análisis de impacto** que hoy casi nadie responde:

- Si se me agota un proveedor, ¿qué agentes se ven afectados y a dónde podrían moverse?
- ¿Qué agentes usan este servidor MCP?
- Si retiro este agente, ¿qué se instaló y dónde hay que limpiar?
- ¿Qué agentes usan esta versión de esta skill?

### 5.3 Origen de cada elemento del inventario

Se implementan primero **Descubierto** y **Creado aquí**. “Registrado” y “Detectado” se difieren hasta tener evidencia de uso (ver backlog condicionado en la sección 8).

| Origen | Cómo entra | Confianza de identificación |
|---|---|---|
| **Descubierto** | El daemon lo encuentra en un harness conocido | Alta |
| **Creado aquí** | Nace en Scout; aparece “detenido” antes de ejecutarse | Total |
| **Registrado** *(diferido)* | El usuario declara un agente de cualquier lenguaje o framework | Declarada |
| **Detectado** *(diferido)* | Señales pasivas (dependencias, procesos) | Baja: siempre “candidato” o “probable”, nunca “confirmado” |

### 5.4 Regla de identidad (`RN-09`)

La identidad de un agente se deriva solo de datos estables (harness + identificador nativo, o identificador asignado por Scout). Nunca de la ruta, la versión del harness o el hash del proyecto. Cambiar la composición de la identidad exige una migración documentada.

### 5.5 Agente frente a sesión

Esta distinción es la causa de la confusión más frecuente:

- Un **agente** es una definición: existe aunque nunca haya corrido.
- Una **sesión** es una ejecución: existe porque un harness trabajó.

El Hito 1 solo conoce sesiones. Las etapas siguientes añaden agentes. La interfaz debe mostrar los dos conceptos con nombres distintos.

> **v1.18 — descubrimiento de definiciones (nivel AGENTE, subset opencode-first):** la spec «descubrimiento de definiciones» v0.1 está adoptada con ajustes del owner. `scout sources` declara el **perímetro** de auditoría (`sources.toml`, independiente; por defecto las rutas conocidas de instalación de los harnesses). `scout definitions` y las secciones ── AGENTS ──/── SKILLS ── de `scout status` (one-shot y `--live`) muestran las definiciones que **existen en el disco** —instaladas o no, ejecutadas o no— con su estado **derivado**:
> - `waiting` — definida, sin ejecuciones ("esperando ejecutarse").
> - `in use` — N sesiones la corrieron (enlace **workdir-aware** vía `session_v2.agent`: una sesión enciende SOLO la definición bajo SU proyecto).
> - `huérfana` — una sesión corrió un agente que ya NO tiene definición en disco (alarma).
> - `MOVED` — la misma huella reapareció en una ruta nueva (alarma anti-evasión: movieron el agente).
>
> Solo se lee el **frontmatter** + una **huella HMAC local** (nunca el cuerpo — RN-03). El **daemon** persiste las ocurrencias en la reconciliación (~60 s, no por evento — §9.4) y `--live` las **lee del buffer** (sin escaneo de filesystem por ciclo). Convención verificada: agente = nombre del archivo (`.opencode/agent/*.md`), skill = `name` del frontmatter (`.opencode/skills/*/SKILL.md`). MCP e instrucciones de proyecto: fases posteriores. **Límite honesto:** las huellas con clave local no son comparables entre máquinas (la comparación de flota/central requiere una identidad de flota futura).

---

## 6. Ciclo de vida y estados

### 6.1 Ciclo de vida del agente

| Estado | Significado |
|---|---|
| **Plantilla** | Existe como definición reutilizable; no está instalada |
| **Detenido** | Creado e instalado en un harness; no corre |
| **En ejecución** | Hay una sesión activa asociada |
| **Pausado** | Suspendido (solo si el adaptador declara la capacidad) |
| **Retirado** | Instalación eliminada; la plantilla se conserva |

| Operación | Desde → Hacia | Precondición | Resultado esperado |
|---|---|---|---|
| Crear | Plantilla → Detenido | Harness compatible disponible; modelo y autenticación autorizados | Archivos creados y registrados; agente en inventario |
| Ejecutar | Detenido → En ejecución | Harness operativo | Sesión asociada al agente |
| Detener | En ejecución → Detenido | Sesión activa | Sesión terminada; agente conservado |
| Pausar / Reanudar | En ejecución ↔ Pausado | Capacidad declarada por el adaptador | Estado reflejado en inventario |
| Modificar | Detenido → Detenido | Confirmación | Cambios registrados con historial |
| Migrar | Detenido → Detenido (otro harness o modelo) | Migration Report aceptado | Despliegue nuevo; anterior retirado |
| Retirar | Cualquiera → Retirado | Confirmación | Lo instalado y sin modificar se elimina según el manifiesto; los archivos modificados a mano no se tocan hasta que el usuario decida (`RN-13`); plantilla conservada; informe de lo retirado |
| Restaurar | Plantilla → Detenido | Plantilla existente | Agente nuevo con identidad nueva |

### 6.2 Estados de salud de una sesión

El **estado de salud** es independiente del ciclo de vida. Es el contrato visible en `status` y `doctor`.

| Estado | Cuándo aplica |
|---|---|
| **OK** | La fuente de datos crece (hay actividad reciente) o la sesión está en reposo legítimo |
| **WARNING** | Sin actividad prolongada con procesos vivos del harness (posible bloqueo), o consumo sobre umbral |
| **CRITICAL** | El harness murió con trabajo en curso, o presupuesto agotado, o un turno terminó en fallo (donde el harness lo expone) |
| **UNKNOWN** | No se puede saber con honestidad: formato ROTO (columna crítica faltante), fuente ilegible, daemon caído o datos obsoletos. (v1.17: un formato NO certificado ya no fuerza UNKNOWN — con la lectura sana se deriva el estado real y la certificación es información de auditoría que solo `doctor` reporta) |

**Motivos válidos de `UNKNOWN` (vigentes, v1.17):** `daemon_not_running`, `stale`, `schema_drift`, `source_unreadable`. `schema_unverified` permanece en el contrato SOLO para muestras persistidas por scouts anteriores (ya no se emite: la verificación mecánica —columnas críticas presentes + lectura sana— decide el estado; el hash observado es bitácora de auditoría en `schema_observations`/`doctor`). `version_unverified` queda **reservado para la Etapa 3**, cuando exista un productor real (pruebas de contrato por versión de harness); no se emite hoy.

**Confianza:** cada muestra es `medido` (leído directamente de la fuente) o `estimado` (derivado, por ejemplo costo calculado o vida inferida).

**Umbrales de consumo (ratificado 2026-12-14):** se evalúan por sesión sobre la ventana de `status.active_window`; son configurables (`tokens_warn`, `tokens_critical`, `cost_warn_usd`, `cost_critical_usd`) y están **desactivados por defecto** (0/ausente). Motivos: `budget_warning` (WARNING) y `budget_exhausted` (CRITICAL). Los tokens son `medido`; el costo, `estimado`. Sin umbral configurado no se emite estado de presupuesto.

**Reglas** (`RN-06`):

1. Ningún estado distinto de OK puede existir sin motivo.
2. Un daemon caído nunca debe dejar el último OK visible como si fuera actual.
3. `status` indica a qué nivel aplica un estado: sesión (medido) frente a harness (estimado), por ejemplo “el harness no tiene procesos vivos” frente a “esta sesión murió”.
4. Una cifra de 0 se distingue de “sin datos”.

---

## 7. Capacidades por adaptador

Cada integración (adaptador) declara qué operaciones soporta. La interfaz muestra la matriz y deshabilita lo no soportado **con la razón**.

| Estado de una capacidad | Significado |
|---|---|
| **Soportado** | La operación completa está probada de extremo a extremo |
| **Parcial** | Funciona con limitaciones documentadas |
| **No soportado** | El harness no lo permite |
| **No verificado** | No se ha probado todavía |

**Matriz actual** (a completar por etapa):

| Operación | OpenCode | Claude Code | Antigravity | Hermes | Codex |
|---|---|---|---|---|---|
| Descubrir y observar | Soportado | Parcial (captura real 2.1.347; subagents/tool_result/resume documentales) | Soportado (JSONL brain transcript; título/modelo/estados reales; `.pb` sin `.db` → UNKNOWN) | No existe | Soportado (jsonl_rollout, captura 0.180.0; subagentes; `.jsonl.zst` omitido) |
| Vincular proceso con sesión | Parcial (best-effort por directorio de trabajo) | Parcial | Best-effort (patrón `antigravity`) | No existe | Best-effort (patrón `codex`) |
| Crear agente | No verificado | No verificado | No verificado | No existe | No verificado |
| Ejecutar / Detener | No verificado | No verificado | No verificado | No existe | No verificado |
| Retirar con limpieza | No verificado | No verificado | No verificado | No existe | No verificado |
| Pausar | No verificado | No verificado | No verificado | No existe | No verificado |
| Cambiar modelo (sesiones futuras) | No verificado | No verificado | No verificado | No existe | No verificado |
| Migrar | No verificado | No verificado | No verificado | No existe | No verificado |

**Decisión de diseño (`R12`) `[DECISIÓN]`:** el vínculo entre un proceso y una sesión concreta depende del directorio de trabajo del proceso y puede no estar disponible. Cuando no lo está, la detección de “harness muerto” degrada a nivel de harness, con confianza `estimado` y motivo explícito. `doctor` reporta si el vínculo está disponible por harness y qué se pierde; el porcentaje por sesión se añadirá cuando el vínculo se implemente (Etapa 3).

---

## 8. Plan por etapas

**Principio:** nadie avanza de etapa sin cumplir su criterio de salida con usuarios externos. Las etapas no llevan fechas porque no hay datos para estimarlas; llevan condiciones.

```
Etapa 0 ─► Etapa 1 ─► Etapa 2 ─► Etapa 3 ─► Etapa 4 ─► Etapa 5
 Cierre     Crear     Activos    Entre      Equipo     Gobierno
 Hito 1                portables  harnesses  (central)
   └──── Carril de validación con usuarios, en paralelo desde el inicio ────┘
```

**Estado vigente (corte 2026-12-31) — Etapa 0, ~2 semanas de pruebas internas.**

- **Pruebas internas (desde 2026-12-15, ~2 semanas):** CI verde en las 3 plataformas (2026-12-20), re-verificación de los encargos de corrección, Antigravity (2026-12-30/31) y Codex (2026-12-31) implementados y probados de extremo a extremo (contenedor + NVIDIA NIM + fixture/hash + sesiones y subagentes reales), descubrimiento de definiciones (v1.18) y convención de etiquetas `<proyecto> · <agente> - <id-corto>` (v1.20).
- **Carril de validación (11.4, V-04):** la síntesis de las dos semanas **no tiene fichas de cohorte todavía** — 0 entrevistas externas (`V-01`..`V-03` pendientes). Sin evidencia de usuarios no se reordena el plan ni se cambia de etapa.
- **Criterios de salida de Etapa 0 aún pendientes:** release descargable con checksums (`RF-0.03`), soak de una semana en dos máquinas (`RF-0.07`), canal público de reportes (`RF-0.08`), y validación externa (10 entrevistas cualificadas + 5 instalaciones externas como señal secundaria).
- **Qué sigue:** cerrar Etapa 0 (publicar release + soak + arrancar cohorte y entrevistas). **No se avanza a Etapa 1 (crear agentes) hasta cumplir el criterio de salida de Etapa 0.**

### Etapa 0 — Cierre del Hito 1 y salida al público

**Objetivo:** dejar el descubrimiento listo para que otras personas lo instalen y lo usen.

**Fuera de alcance:** funciones nuevas, Hermes, firma empresarial, instalador gráfico, actualizaciones automáticas.

| ID | Requisito | Prioridad |
|---|---|---|
| `RF-0.01` | La integración continua se ejecuta en Windows, macOS y Linux contra el repositorio remoto y queda en verde, incluidas las pruebas de privacidad y de presupuesto de recursos | Debe |
| `RF-0.02` | El parser de Claude Code se valida con una captura de una instalación real (versión registrada); el hash de la captura se registra en `KnownSchemaHashes` y `doctor` reporta la brecha de certificación como información de auditoría (v1.17: `schema_unverified` ya no es un estado — el parser deriva el estado real de los datos mecánicamente verificados) | Debe |
| `RF-0.03` | Existe una release descargable con binarios por plataforma y sumas de verificación; instalar no requiere tener Go | Debe |
| `RF-0.04` | El nombre del producto se verifica en GitHub, PyPI y npm, o se decide renombrar antes de publicar | Debe |
| `RF-0.05` | El README declara qué hace y qué no hace el producto, y las limitaciones por harness | Debe |
| `RF-0.06` | La supervisión del daemon se verifica en Linux (`systemd --user`) y macOS (LaunchAgent), o se documenta el límite conocido | Debería |
| `RF-0.07` | El daemon funciona una semana sin intervención en al menos dos máquinas, y `status` coincide con lo que el usuario ve en sus herramientas | Debe |
| `RF-0.08` | Existe un canal público para reportar problemas, con plantilla | Debería |
| `RF-0.09` | Se decide la licencia del proyecto de código abierto antes de publicar | Debe |
| `RF-0.10` | Los umbrales de consumo (tokens/costo) son configurables y se evalúan por sesión sobre la ventana de `status.active_window`; desactivados por defecto, con motivos `budget_warning`/`budget_exhausted` | Debe |
| `RF-0.11` | Todo `--json` declara `contract_version`, independiente de `schema_version` del buffer; un cambio de contrato sube la versión | Debe |

**Criterio de salida:** CI verde en las tres plataformas; Claude Code verificado con captura real 2.1.347 (mock Anthropic, 2026-12-15; subagents/tool_result/resume documentales); una semana sin caídas en dos máquinas; release publicada; nombre verificado, README honesto y licencia decidida; umbrales y `contract_version` implementados; re-verificados los cinco encargos cerrados.

**Preguntas guía para criterios:** ¿qué hace el usuario si la verificación de macOS revela un límite? (se documenta y no bloquea el cierre); ¿qué significa “status coincide con la realidad” y con qué dato de comparación?; ¿cómo se prueba la instalación en una máquina limpia?

### Carril de validación (paralelo a todas las etapas)

Ver sección 11. Requisitos de actividad:

| ID | Actividad | Prioridad |
|---|---|---|
| `V-01` | Definir una cohorte fija de unos 10 socios de diseño con criterios de inclusión (usan 2 o más harnesses o agentes a diario; se admiten excepciones justificadas) | Debe |
| `V-02` | Guion de entrevista basado en comportamiento real, no en opiniones | Debe |
| `V-03` | Registro de evidencia por entrevista con plantilla común | Debe |
| `V-04` | Síntesis cada dos semanas que decide si el orden de las etapas cambia | Debe |

**Criterio de salida de validación (etapa 0):** 10 entrevistas cualificadas basadas en comportamiento; al menos un problema recurrente demostrado (“muéstrame cómo lo haces hoy”) en varias de ellas; 5 instalaciones externas como **señal secundaria** de interés.

> Nota: el monitor actual solo observa, y observar por sí solo no es el valor del producto. Por eso en esta etapa se valida el **problema**, no el uso del monitor.

### Etapa 1 — Creación de agentes

**Objetivo:** convertir Scout de algo que observa agentes en algo desde lo que se crean.

**Decisión pendiente:** el harness de esta etapa lo decide la cohorte. Candidato interno: OpenCode (mejores datos y modelos gratuitos para pruebas).

**Fuera de alcance:** equipos autónomos, migración universal, central, marketplace, orquestación automática.

| ID | Requisito | Prioridad |
|---|---|---|
| `RF-1.01` | Existe el concepto de **plantilla** de agente: nombre, rol, instrucciones, herramientas, skills opcionales, modelo por defecto | Debe |
| `RF-1.02` | Se puede **crear un agente desde una plantilla** eligiendo harness compatible, modelo y mecanismo de autenticación autorizado | Debe |
| `RF-1.03` | La creación escribe solo en ubicaciones declaradas por el adaptador y **registra cada archivo creado y su huella de contenido** (manifiesto de instalación) | Debe |
| `RF-1.04` | El agente creado recibe identidad persistente y aparece en el inventario como **Detenido**, con origen “Creado aquí” | Debe |
| `RF-1.05` | Se puede **ejecutar** el agente en el harness y la ejecución queda registrada | Debe |
| `RF-1.06` | La sesión observada se **vincula** con el agente que la originó | Debe |
| `RF-1.07` | Se puede **detener** el agente | Debe |
| `RF-1.08` | **Retirar** un agente elimina lo instalado según el manifiesto, conserva la plantilla y las skills, entrega un informe de lo retirado y reporta cualquier fallo parcial (nunca en silencio). Si un archivo difiere de su huella original, se **detiene el borrado de ese archivo** y se pide una decisión explícita (`RN-13`) | Debe |
| `RF-1.09` | Se puede crear un agente nuevo desde una plantilla conservada tras un retiro | Debe |
| `RF-1.10` | El **inventario unificado** muestra juntos agentes creados y sesiones descubiertas, con columna de origen, distinguiendo claramente agente de sesión | Debe |
| `RF-1.11` | Las operaciones de escritura ofrecen **previsualización** (qué se creará o retirará) antes de confirmar | Debería |
| `RF-1.12` | Las operaciones de escritura viven en un componente separado del daemon de observación y piden confirmación explícita (`RN-02`) | Debe |
| `RF-1.13` | El inventario puede agruparse por carpeta de proyecto | Podría |

**Criterio de salida:** 3 usuarios externos completan el flujo; al menos 3 usan los agentes creados durante dos semanas y **al menos 2 vuelven a crear, modificar o administrar agentes por una necesidad real** (no por probar); crean más de un agente; el retiro nunca destruye plantillas, skills ni archivos modificados por el usuario; sin errores críticos de permisos o ejecución.

**Preguntas guía para criterios:**

- Archivos editados a mano antes del retiro: la regla ya está decidida (`RN-13`: se detiene y se pregunta). Falta definir qué opciones se ofrecen al usuario.
- ¿Qué pasa si el harness elegido no está instalado o cambió de versión?
- ¿Qué pasa si dos agentes tienen el mismo nombre?
- ¿Qué pasa si la creación falla a mitad (archivos parciales)? ¿Se revierte?
- ¿Cómo se identifica la sesión de un agente creado? ¿Por una marca en la configuración o por convención de nombre? `[PENDIENTE]` (depende de lo que permita cada harness; verificar técnicamente).
- ¿Qué ve el usuario si el agente nunca se ejecutó?

### Etapa 2 — Activos portables (skills y MCP)

**Objetivo:** que las skills y las herramientas MCP dejen de estar encerradas en cada harness y se puedan reutilizar.

| ID | Requisito | Prioridad |
|---|---|---|
| `RF-2.01` | Inventario de **skills** por harness: nombre, ubicación local, versión si existe | Debe |
| `RF-2.02` | **Biblioteca** de skills reutilizables en el formato abierto Agent Skills (carpeta con `SKILL.md`) | Debe |
| `RF-2.03` | Importar y exportar skills | Debe |
| `RF-2.04` | Versionar skills y ver qué agentes usan cada versión | Debería |
| `RF-2.05` | Antes de actualizar una skill, ver qué agentes se verían afectados | Debería |
| `RF-2.06` | Inventario de **servidores MCP y herramientas** por agente: nombre, transporte, alcance; **nunca** credenciales ni valores de variables de entorno (`RN-04`) | Debe |
| `RF-2.08` | Las relaciones agente ↔ skill ↔ herramienta ↔ modelo se pueden consultar (“¿qué agentes usan X?”) | Debe |

**Criterio de salida:** 3 usuarios reutilizan una misma skill en agentes distintos; al menos uno demuestra ahorro de tiempo medido frente al proceso manual.

**Experimento de portabilidad:** crear dos agentes con la misma skill; actualizar la skill y observar el efecto en ambos; probarla en un segundo harness. Medir: porcentaje de activos reutilizable sin cambios, modificaciones necesarias, dependencias incompatibles y tiempo ahorrado.

**Preguntas guía:** ¿qué ocurre si una skill depende de una herramienta que el segundo harness no tiene?; ¿qué información de una configuración de MCP es segura de mostrar?; ¿cómo se detecta que dos copias de una skill divergieron?

### Etapa 3 — Gestión entre harnesses

**Objetivo:** demostrar que el producto no depende de un solo harness.

**Condición de entrada:** la etapa 2 demostró demanda por portabilidad.

| ID | Requisito | Prioridad |
|---|---|---|
| `RF-3.01` | Adaptador con ciclo completo (candidato: Claude Code, que ya observa de forma parcial): crear, ejecutar, detener, retirar | Debe |
| `RF-3.02` | La **matriz de capacidades** por adaptador es visible en la herramienta (Soportado / Parcial / No soportado / No verificado) | Debe |
| `RF-3.03` | **Migration Report** antes de migrar: por componente (skills, modelo, herramientas, permisos, estado de ejecución), clasificado como *Compatible*, *Requiere adaptación* o *No portable*, con motivo | Debe |
| `RF-3.04` | La migración exige confirmación y no se ejecuta si hay elementos críticos *No portable* sin aceptación explícita | Debe |
| `RF-3.05` | **Cambio de modelo para sesiones futuras** (no altera una sesión en curso) | Debe |
| `RF-3.06` | Toda migración queda registrada y se puede revertir a la configuración anterior | Debería |
| `RF-3.07` | Pruebas de contrato por versión de cada harness (manifiestos y fixtures) para detectar cambios de formato | Debe |
| `RF-3.08` | La herramienta avisa del límite contractual (`RN-05`): no traslada suscripciones y muestra qué mecanismo de autenticación requiere el destino | Debe |
| `RF-3.09` | Inventario de **modelos y proveedores configurados** por harness (solo nombre y presencia de configuración), necesario para saber a qué destinos puede migrar un agente | Debe |

**Ejemplo ilustrativo de Migration Report** (no es un resultado real de compatibilidad):

| Componente | Clasificación | Motivo |
|---|---|---|
| Skills | Compatible | Formato abierto compartido |
| Configuración del modelo | Requiere adaptación | El destino usa otro proveedor |
| Herramientas MCP | Compatible | Mismo protocolo |
| Permisos específicos del harness | Revisar | Sin equivalente directo |
| Estado de la sesión en curso | No portable | No se transfiere entre harnesses |

**Criterio de salida:** 3 usuarios realizan una migración o adaptación y al menos uno usa el resultado en su trabajo habitual.

### Etapa 4 — Espacio de equipo (central de solo lectura)

**Condición de entrada `[DECISIÓN]`:** aparece demanda observable (al menos dos equipos piden ver agentes de varias máquinas o compartir skills). No se construye por intuición.

| ID | Requisito | Prioridad |
|---|---|---|
| `RF-4.01` | Cada nodo envía datos a la central de forma **saliente, autenticada y opt-in**; sin puertos de entrada (`RN-12`) | Debe |
| `RF-4.02` | El nodo funciona completo sin conexión; los envíos se reintentan sin duplicar | Debe |
| `RF-4.03` | Vista central: máquinas registradas, agentes, sesiones activas, estados con motivo y confianza | Debe |
| `RF-4.04` | **Política de rutas hacia fuera:** hash (por defecto) o nombre de carpeta (basename); la ruta en claro **no sale del host** (`RN-03`) | Debe |
| `RF-4.05` | Cada persona puede ver exactamente qué se reporta sobre ella | Debe |
| `RF-4.06` | Skills compartidas entre miembros del equipo | Debería |
| `RF-4.07` | Vistas agregadas por proyecto o equipo; el desglose individual solo tras decisión explícita | Debería |
| `RF-4.08` | Costo por proyecto, marcando lo medido y lo estimado | Debería |

**Criterio de salida:** dos equipos pequeños la usan de forma recurrente y declaran que perderían una capacidad importante si dejaran de tenerla.

**Preguntas guía:** ¿qué ve un líder y qué no debería ver sin consentimiento?; ¿qué ocurre si un nodo estuvo desconectado una semana?; ¿cómo se revoca el acceso de una máquina?

### Etapa 5 — Gobierno

**Condición de entrada `[DECISIÓN]`:** existe un piloto con comprador identificado y un problema concreto de gobierno.

| ID | Requisito | Prioridad |
|---|---|---|
| `RF-5.01` | Operaciones remotas **tipadas** de lista cerrada, firmadas, con política local que puede rechazarlas, interruptor local para desactivarlas y registro de auditoría (`RN-08`) | Debe |
| `RF-5.02` | **Presupuestos** por agente o proyecto con aviso; el **corte** solo se aplica si los umbrales de `RF-0.10` están activados y donde el tráfico pase por la plataforma (claves de API, modelos locales). Con suscripciones, solo observación y estimación, sin corte (`RN-05`) | Debe |
| `RF-5.03` | **Políticas de MCP:** permitir o bloquear por servidor y herramienta; aprobación humana para acciones de escritura o destructivas | Debe |
| `RF-5.04` | **Dueño obligatorio** por agente y detección de agentes huérfanos | Debería |
| `RF-5.05` | **Auditoría** que permita reconstruir quién autorizó cada cambio y qué política se aplicó | Debe |
| `RF-5.06` | Roles, permisos y SSO | Podría |

**Criterio de salida:** un cliente acepta pagar por resolver un problema de gobierno que no resuelve con lo que ya usa.

---

### Backlog condicionado — agentes de otros orígenes

**Visión:** ver en un solo inventario agentes creados con cualquier framework o lenguaje, no solo los de los harnesses conocidos. No se implementa hasta tener evidencia de uso.

**Condición de entrada:** al menos 3 miembros de la cohorte usan agentes hechos con frameworks o código propio y piden verlos en el inventario (registrado en sus fichas de evidencia, sección 11.3).

| ID | Requisito | Prioridad |
|---|---|---|
| `RF-B.01` | **Registro explícito** de un agente de cualquier lenguaje o framework: nombre, host y cómo reconocer su proceso (nivel “declarado”) | Debería |
| `RF-B.02` | Contrato opcional de **latido**: el agente escribe periódicamente un archivo con su estado, en un formato documentado | Podría |
| `RF-B.03` | **Sugerencias** de detección pasiva (proyectos con frameworks de agentes, procesos que hablan con proveedores de modelos), siempre etiquetadas “candidato” o “probable” y nunca presentadas como confirmadas | Podría |

**Niveles de compromiso de un agente externo:**

| Nivel | El agente entrega | Scout obtiene |
|---|---|---|
| 0 Declarado | Nada; el usuario lo registra | Presencia y si el proceso vive |
| 1 Latido | Archivo con estado cada N segundos | Salud real |
| 2 Métricas | Modelo, tokens, costo | Consumo y cuota |
| 3 Gobierno | Acepta órdenes | Control (etapa 5) |

---

## 9. Requisitos no funcionales

Las cifras son tomadas del Hito 1 y están `[REPORTADO]`; se midieron en Windows y ahora también en CI de las 3 plataformas (gate de presupuesto, 2026-12-20). Cambian entre runners.

| ID | Requisito | Referencia |
|---|---|---|
| `RNF-01` | Memoria: residente por debajo de 50 MB; tope propio para el barrido en frío a escala extrema (46 MB reportado) | Reportado: 42,6 a 43,1 MB a escala completa |
| `RNF-02` | CPU: menos de 1 % en reposo y menos de 2 % bajo ráfaga de eventos (meta de eficiencia) | Reportado: reposo 0,10–0,61 %, tormenta ubuntu 0,67 %. En CI-windows la tormenta mide ~2,3 % (Defender cobra tiempo-kernel al daemon); el cap de seguridad absoluto es 3,0 % (decisión 2026-12-20, §15.1) |
| `RNF-03` | `status` con el daemon activo: menos de 1 s con 1000 sesiones raíz. En frío (sin datos previos): menos de 30 s | Reportado: 43 ms y 11,8 s |
| `RNF-04` | Plataformas: Windows, macOS y Linux. Linux y macOS son los objetivos principales del daemon; la CI prueba siempre las tres | **Verificado**: CI verde en las 3 plataformas (2026-12-20) |
| `RNF-05` | Sin privilegios elevados en ningún componente | `RN-03`, `RN-12` |
| `RNF-06` | Privacidad: prueba canario en CI (secretos falsos que no deben aparecer en almacenamiento, registros ni salidas); la salida de `doctor` es segura para pegar en un reporte público | |
| `RNF-07` | Resiliencia: una muerte abrupta del proceso no duplica ni pierde datos; el daemon reclama un bloqueo huérfano y está supervisado | |
| `RNF-08` | Contratos de salida estables: `--json` con `contract_version` (independiente de `schema_version` del buffer); cambios de contrato exigen subir la versión | |
| `RNF-09` | Distribución: binario único, sin dependencias de runtime ni de compilación nativa, con licencias permisivas (MIT para Scout, ratificada 2026-12-14) | |
| `RNF-10` | Una vista en vivo no altera el funcionamiento del daemon ni hace crecer el almacenamiento | |

---

## 10. Métricas

### 10.1 Métrica principal (North Star)

**Desarrolladores externos retenidos semanalmente:** personas ajenas al equipo que vuelven en una segunda semana y realizan una **acción de valor**: crear un agente, reutilizar una skill, descubrir o administrar un agente, ejecutar una operación de ciclo de vida, migrar o adaptar un agente.

**Se miden por separado**, sin sumarlos en un solo número para decidir: *creación recurrente* (vuelve a crear, modificar o administrar agentes), *reutilización* (usa una skill en más de un agente) y *migración* (completa una migración o adaptación).

### 10.2 Tres niveles que no deben confundirse

| Nivel | Definición | Ejemplo |
|---|---|---|
| **Adquisición** | Instala | Descarga y ejecuta `install` |
| **Activación** | Completa una tarea útil | Crea su primer agente |
| **Retención** | Vuelve porque lo necesita otra vez | Crea otro agente la semana siguiente |

### 10.3 Indicador principal por etapa

| Etapa | Indicador |
|---|---|
| 0 | Entrevistas cualificadas y problemas recurrentes demostrados (instalaciones externas como señal secundaria) |
| 1 | Agentes creados y vueltos a usar |
| 2 | Skills reutilizadas en agentes distintos |
| 3 | Migraciones o adaptaciones completadas |
| 4 | Equipos activos de forma recurrente |
| 5 | Clientes dispuestos a pagar |

**Transversales:** tiempo hasta completar la primera tarea; tasa de éxito de las operaciones; retención a 2 y 4 semanas; problemas críticos por usuario activo.

**Métrica de madurez de largo plazo** (cuando existan central y gobierno): porcentaje de los agentes de una persona o equipo que están inventariados, con dueño asignado y dentro de un presupuesto.

**No se usan como éxito:** número de sesiones, tokens registrados o harnesses soportados.

---

## 11. Validación con usuarios

### 11.1 Cohorte

Unos 10 **socios de diseño** estables durante todo el proyecto, no reclutas nuevos en cada etapa. Criterio de inclusión: usan agentes de IA con regularidad, preferiblemente con dos o más harnesses; se admiten excepciones si demuestran el problema. Deben tener el problema; no tienen por qué ser amigos del proyecto.

### 11.2 Guion de entrevista (basado en comportamiento)

No se pregunta “¿te gustaría usarlo?”. Se pregunta:

1. ¿Cuántos agentes usas hoy y en qué herramientas?
2. ¿Cómo creas y organizas tus agentes?
3. ¿Cómo reutilizas skills entre proyectos o herramientas?
4. ¿Qué haces cuando se te agota la cuota o necesitas cambiar de herramienta o de modelo?
5. ¿Cómo sabes qué agentes ya no usas?
6. ¿Qué herramientas usas hoy para esto?
7. ¿Cuál fue la tarea de este tipo que más tiempo te hizo perder recientemente?
8. **“¿Puedes mostrarme cómo lo haces ahora?”** (la pregunta decisiva)

### 11.3 Registro de evidencia (una ficha por entrevista)

| Campo | Contenido |
|---|---|
| Perfil | Harnesses, modelos y cantidad de agentes que usa |
| Problema demostrado | Lo que mostró, no lo que dijo |
| Frecuencia | Cuántas veces ocurre |
| Solución actual | Cómo lo resuelve hoy |
| Costo del problema | Tiempo o dinero que le cuesta |
| Citas literales | Sin interpretar |
| Señal de compromiso | Instala, comparte datos, vuelve |

### 11.4 Regla de síntesis

Cada dos semanas se revisan las fichas. Si el problema dominante no es el que asume el orden de etapas (por ejemplo, compartir skills pesa más que crear agentes), se reordena el plan. Cumplir diez entrevistas no basta para avanzar: se necesita el criterio de salida de la etapa.

---

## 12. Condiciones de parada y cambio de rumbo

| Situación | Decisión |
|---|---|
| Nadie identifica el problema tras varios intentos de difusión distintos | Revisar propuesta de valor y mensaje antes de construir más |
| Instalan, pero no crean agentes | Revisar la experiencia de creación |
| Crean, pero no vuelven | Investigar retención antes de ampliar |
| Reutilizan skills, pero no migran | Priorizar biblioteca y portabilidad de skills |
| Un solo harness concentra toda la demanda | Considerar especialización temporal en ese harness |
| Los adaptadores cuestan demasiado de mantener | Reducir alcance y estandarizar interfaces |
| Los equipos no piden central | No construir central |
| Nadie paga por gobierno | No construir plataforma empresarial |
| Un proveedor grande lanza algo equivalente y gratuito | Comprobar si la neutralidad entre harnesses, la portabilidad y lo local siguen siendo valorados; si no se perciben, es señal de parar |

Un competidor que lance una función gratuita no obliga por sí solo a abandonar: obliga a comprobar si aún existe una ventaja que el usuario valore.

---

## 13. Riesgos

| Riesgo | Impacto | Mitigación |
|---|---|---|
| **No hay evidencia de que alguien lo quiera** (hasta ahora solo lo ha usado el equipo) | Muy alto | Carril de validación desde el día uno; criterios de salida con externos |
| **Dispersión del alcance** | Alto | `RN-00`, `RN-10`, `RN-11` y criterios de etapa |
| **Los harnesses cambian sus formatos** | Alto | Manifiestos declarativos, pruebas de contrato por versión, estado `UNKNOWN` en vez de datos falsos |
| **Crear escribe en configuraciones ajenas** | Alto | Componente separado, previsualización, manifiesto de instalación, retiro verificado |
| **Restricciones contractuales de suscripciones** | Alto | `RN-05`; diseñar para claves de API y modelos locales; la cuota de suscripción solo se estima |
| **Canal de control remoto inseguro** | Muy alto | `RN-08`; operaciones tipadas, firmadas, auditadas y rechazables localmente; solo en etapa 5 |
| **Competidores grandes** (registros y planos de control de proveedores de nube y de gateways) | Alto | Neutralidad entre harnesses, local primero, creación y retiro limpio como diferenciadores a demostrar |
| **El dato mostrado es incorrecto y destruye la confianza** | Alto | `RN-06`: `UNKNOWN` con motivo y etiqueta medido o estimado |
| **El usuario siente vigilancia** | Medio | Transparencia (`RF-4.05`), agregados por defecto, desglose individual solo por decisión explícita |
| **Mediciones solo en Windows** | Medio | `RF-0.01`, `RF-0.06`; no declarar soporte sin ejecutar en cada sistema |
| **Costo de mantener adaptadores** | Alto | Una integración a la vez (`RN-10`); formato declarativo |
| **Las skills sustituyen la noción de agente** | Medio | Modelo de dominio simple con objetos distintos; el producto no se ata a la palabra “agente” (ver 13.1) |

### 13.1 Nota sobre skills y agentes `[HECHO]` con matiz

Dos investigadores de Anthropic presentaron en diciembre de 2025 la charla “Don’t Build Agents, Build Skills Instead”: proponen un agente general apoyado en una biblioteca de skills, en lugar de un agente nuevo por cada caso. No sostienen que los agentes desaparezcan. Las skills se publicaron como estándar abierto. **Implicación:** el producto no debe atarse a la palabra “agente”: gestiona agentes, skills, herramientas, equipos, despliegues y sesiones como objetos distintos, y un “equipo de marketing” puede resolverse con uno o varios agentes y varias skills. El modelo de dominio se mantiene simple y se generaliza solo si hace falta.

---

## 14. Competencia y diferenciación

Estas notas resumen una revisión del mercado a finales de 2026. Los productos cambian con rapidez: verificar antes de usarlas en decisiones.

| Categoría | Ejemplos | Qué cubren | Certeza |
|---|---|---|---|
| Planos de control y gateways | LiteLLM Agent Platform (experimental), OpenHands, Warp Oz (comercial) | Orquestación o gobierno de agentes de código entre harnesses | `[HECHO]` según artículos de prensa y blogs de los propios proveedores |
| Registros de agentes de plataformas en la nube | Google Cloud Agent Registry | Registro y gobierno de agentes, MCP y skills | `[REPORTADO]` por un informe externo; no verificado de forma independiente |
| Observabilidad de agentes | Langfuse, LangSmith, Arize Phoenix, Comet Opik, MLflow, Datadog | Trazas, evaluación, costos | `[HECHO]` |
| Plataformas de creación | Frameworks, constructores low-code y servicios de los grandes proveedores | Crear agentes dentro de su ecosistema | `[HECHO]` |

**Diferenciación a demostrar `[HIPÓTESIS]`:**

1. Neutralidad entre harnesses, modelos y máquinas.
2. Local primero, sin necesidad de central ni de enviar contenido.
3. Creación e inventario unificado (agentes creados y descubiertos en un solo lugar).
4. Skills portables con un informe honesto de lo que se pierde al migrar.
5. Retiro limpio y verificable.

No se compite construyendo otro panel de trazas ni otro framework.

---

## 15. Decisiones

### 15.1 Tomadas

| Decisión | Valor |
|---|---|
| Mercado inicial | Desarrolladores individuales con varios harnesses |
| Puerta de entrada | Crear agentes |
| Interfaz inicial | CLI primero; interfaz visual ligera después |
| Hermes | Pospuesto |
| Segundo harness | Tras demostrar la portabilidad en la etapa 2 |
| Central | Solo con demanda observable (etapa 4) |
| Gobierno | Solo con comprador identificado (etapa 5) |
| Precios | No se fijan hasta validar disposición a pagar |
| Formato de skills | Estándar abierto Agent Skills |
| Observar y actuar | Componentes separados (`RN-02`) |
| Nombre del producto | **Scout** (producto y repo), ratificado 2026-12-14 |
| Licencia | **MIT**, copyright **Mirlum Tools** |
| Umbrales de consumo | Configurables, **desactivados por defecto** (`RF-0.10`) |
| Versión de contrato CLI | **`contract_version`**, independiente del `schema_version` del buffer (`RF-0.11`) |
| Rutas hacia fuera | **hash o basename**; la ruta en claro no sale del host (`RN-03`) |
| Cap de CPU en tormenta (red de seguridad) | **3.0 %** (subido de 2.0 %, decisión del propietario 2026-12-20): la tormenta en CI-windows mide ~2.3 % (aperturas de archivo inherentes + Defender minifilter cobrando tiempo-kernel al daemon); la meta de eficiencia <2 % no cambia (ubuntu 0.67 %); el cap absoluto sigue siendo la red de seguridad (R9). Detalle técnico: DESIGN §9.4 |
| Umbral de línea base débil (CPU) | **0.30 %** (subido de 0.05 %, decisión del propietario 2026-12-20): el reposo de macOS varía 0.08–0.18 % (prober darwin ~18 ms/tick); por debajo se salta el chequeo relativo y gobierna el cap absoluto (R9) |

### 15.2 Decisiones aprobadas en la revisión

| Tema | Decisión |
|---|---|
| Experiencia principal `[DECISIÓN]` | Espacio de trabajo con el **inventario como pantalla inicial** y **“Crear agente” como acción principal**; CLI primero |
| Orígenes del inventario `[DECISIÓN]` | Primero “Descubierto” y “Creado aquí”; “Registrado” y “Detectado” quedan en backlog condicionado |
| Archivos modificados a mano `[DECISIÓN]` | Nunca se borran de forma automática (`RN-13`) |
| Portabilidad `[DECISIÓN]` | No se promete de forma universal; se demuestra adaptador por adaptador (`RN-14`) |

### 15.2.1 Propuesta a confirmar

| Tema | Propuesta |
|---|---|
| Pantalla del inventario | Agrupar por carpeta de proyecto; contar “agentes activos” por sesiones raíz con actividad; ocultar por defecto las sesiones sin actividad |

### 15.3 Pendientes

| Tema | Quién decide | Cuándo |
|---|---|---|
| Harness de la etapa 1 | Producto, según la cohorte | Antes de empezar la etapa 1 |
| Cómo se vincula una definición con su sesión (marca en configuración o convención de nombre) | Ingeniería, verificando cada harness | Durante la etapa 1 |
| Formato y ubicación de la biblioteca de plantillas | Ingeniería y producto | Etapa 1 |
| Cuándo entra Hermes | Producto, según la cohorte | Tras la etapa 3 |

---

## 16. Fuera de alcance (por ahora)

Panel web avanzado · marketplace público de agentes · facturación · multiinquilino · SSO · orquestación autónoma compleja · soporte simultáneo de múltiples harnesses nuevos · analítica empresarial avanzada · instaladores gráficos · firma y notarización de binarios · lectura del contenido de conversaciones · acciones remotas arbitrarias · agentes de negocio para usuarios no técnicos.

---

## 17. Guía para redactar criterios de aceptación

### 17.1 Qué se espera

Para cada requisito `RF-n.nn` con prioridad *Debe* o *Debería*, redacte uno o más criterios. Cada criterio debe poder ejecutarse y dar un resultado de “cumple” o “no cumple” sin interpretación.

### 17.2 Formato

> **Dado** [contexto y datos de partida] **cuando** [acción del usuario o evento] **entonces** [resultado observable y medible].

### 17.3 Lista de comprobación de calidad

Antes de dar por bueno un criterio, verifique que:

- [ ] Es **observable**: se puede ver en una salida, un archivo o un estado.
- [ ] Es **medible**: tiene un valor, umbral o conteo cuando aplica.
- [ ] Indica los **datos de prueba** (por ejemplo, un árbol con N sesiones, una instalación real de cierta versión).
- [ ] Indica la **plataforma** (Windows, macOS, Linux) o dice que aplica a las tres.
- [ ] Incluye al menos un **caso negativo** (qué pasa cuando falla).
- [ ] Incluye los **casos límite** relevantes.
- [ ] Respeta las reglas `RN-01` a `RN-14` (no las contradice).

### 17.4 Casos transversales que todo criterio debe considerar

| Caso | Pregunta |
|---|---|
| Privacidad | ¿Aparece contenido, una ruta en claro o un secreto en algún almacenamiento, registro o exportación? (prueba canario) |
| Honestidad del dato | Si el dato no está disponible, ¿se muestra `UNKNOWN` con motivo, y se distingue medido de estimado? |
| Reinicio abrupto | Si el proceso muere a mitad de una operación, ¿se pierden o duplican datos? |
| Idempotencia | Si se repite la operación, ¿el resultado es el mismo? |
| Harness cerrado o ausente | ¿Qué ocurre si el harness no corre o no está instalado? |
| Permisos | ¿Qué ocurre sin permiso de lectura o escritura? |
| Plataformas | ¿Se comporta igual en Windows, macOS y Linux? |
| Sin conexión | ¿Funciona sin red? (`RN-01`) |
| Salida redirigida | ¿La salida a un archivo o tubería es válida (sin secuencias de color)? |
| Contrato de salida | ¿El `--json` declara `contract_version` y se subió si cambió una clave o semántica? |

### 17.5 Ejemplos ilustrativos

Son ejemplos del formato, no criterios definitivos.

**`RF-1.08` — Retirar un agente**

1. *Dado* un agente creado en un harness con 4 archivos registrados en su manifiesto, *cuando* el usuario confirma el retiro, *entonces* los 4 archivos ya no existen, el agente aparece como Retirado y se muestra un informe con los 4 elementos eliminados.
2. *Dado* el mismo agente con una skill asociada, *cuando* se retira, *entonces* la plantilla y la skill siguen disponibles en la biblioteca.
3. *Dado* un agente cuyo archivo instalado fue modificado a mano, *cuando* se retira, *entonces* ese archivo no se borra, el informe lo indica y se pide una decisión explícita al usuario. *(Regla `RN-13`. El funcional define las opciones que se ofrecen: por ejemplo conservar, guardar copia y borrar, o cancelar el retiro.)*
4. *Dado* un retiro en el que uno de los archivos no se puede eliminar por permisos, *cuando* termina la operación, *entonces* el informe reporta el fallo parcial y el agente no figura como Retirado.

**`RF-3.03` — Migration Report**

1. *Dado* un agente con 2 skills, 1 servidor MCP y un modelo de proveedor A, *cuando* se solicita migrarlo a un harness cuyo proveedor es B, *entonces* el informe clasifica cada componente como Compatible, Requiere adaptación o No portable, con motivo, antes de cualquier cambio.
2. *Dado* un informe con un elemento crítico No portable, *cuando* el usuario intenta continuar sin aceptarlo, *entonces* la migración no se ejecuta.

**`RF-0.07` — Una semana sin intervención**

1. *Dado* el daemon instalado en dos máquinas, *cuando* transcurren 7 días de uso normal, *entonces* no hay periodos de daemon caído superiores al umbral definido sin que `status` los haya mostrado, y los reinicios automáticos quedan registrados.

### 17.6 Plantilla de trazabilidad

| Requisito | Regla(s) que cumple | Criterio(s) de aceptación | Datos de prueba | Plataformas | Responsable | Estado |
|---|---|---|---|---|---|---|
| `RF-1.08` | `RN-02`, `RN-03`, `RN-06` | | | | | |
| … | | | | | | |

### 17.7 Definición de terminado de un requisito

Un requisito está terminado cuando: sus criterios están redactados y aprobados; se ejecutan y pasan en las plataformas indicadas; la prueba canario de privacidad sigue en verde; la documentación de usuario lo refleja; y, si cambia un contrato de salida, se subió su `contract_version`.

---

## 18. Apéndices

### 18.1 Glosario

| Término | Definición |
|---|---|
| **Agente** | Definición de un rol con instrucciones, herramientas y modelo; existe aunque no haya corrido |
| **Sesión** | Una ejecución observada de un agente |
| **Harness** | Entorno de ejecución que envuelve al modelo (por ejemplo Claude Code, OpenCode) |
| **Daemon** | Proceso residente de observación, por usuario, sin privilegios |
| **Adaptador** | Pieza que traduce entre Scout y un harness; declara sus capacidades |
| **Skill** | Carpeta con instrucciones, scripts y recursos que un agente carga cuando la necesita |
| **MCP** | Model Context Protocol: estándar para conectar herramientas y datos a un agente |
| **Plantilla** | Definición de agente reutilizable, sin instalar |
| **Despliegue** | Un agente instalado en un harness de un host |
| **Manifiesto de instalación** | Registro de cada archivo que Scout creó, usado para retirar sin residuos |
| **Migration Report** | Informe previo a una migración que clasifica cada componente por portabilidad |
| **Canario** | Prueba automática que siembra secretos falsos y verifica que nunca se almacenan |
| **UNKNOWN** | Estado que significa “no se puede saber”, siempre con motivo |
| **Medido / Estimado** | Dato leído directamente de la fuente / dato derivado o inferido |

### 18.2 Fuentes consultadas

Las cifras de encuestas provienen de proveedores con interés comercial; úselas como señal de dirección y no como medición del mercado.

- Anthropic, “Equipping agents for the real world with Agent Skills” (anthropic.com/engineering).
- Charla “Don’t Build Agents, Build Skills Instead”, AI Engineer Code Summit 2025.
- Cobertura sobre el estándar abierto Agent Skills (VentureBeat) y especificación en agentskills.io.
- Documentación legal y de cumplimiento de Claude Code (code.claude.com/docs/en/legal-and-compliance); cobertura de The Register del 20 de febrero y del 6 de abril de 2026.
- Blog de LiteLLM sobre plano de control de agentes; SD Times sobre Warp Oz; TFiR sobre el plano de control de OpenHands.
- Encuestas de OutSystems, Okta, VentureBeat y Dataiku sobre dispersión y gobierno de agentes.
- Informes de FinOps Foundation y TechRepublic sobre costos de agentes.

### 18.3 Historial de versiones

| Versión | Fecha | Cambios |
|---|---|---|
| 1.0 | 10-dic-2026 | Primera versión consolidada: visión, modelo de dominio, plan por etapas con requisitos, métricas, validación y guía de criterios |
| 1.1 | 10-dic-2026 | Incorpora la revisión: alcance de la promesa de compatibilidad; cohorte con excepciones; origen reducido a Descubierto y Creado aquí; reglas `RN-13` (archivos modificados) y `RN-14` (sin portabilidad universal); etapa 0 sin exigir uso del monitor; etapa 1 con retorno por necesidad real; etapa 2 concentrada en skills y MCP, con backlog condicionado; métricas por separado; jerarquía de fuentes de verdad, ruta de lectura y gobierno del documento |
| 1.2 | 14-dic-2026 | Renombrado a **Mirlum**; ratificados nombre, licencia **MIT** (Mirlum Tools), **umbrales desactivados por defecto**, **`contract_version`** y **rutas hash/basename**; corregidas las contradicciones de honestidad (CI no ejecutada, `version_unverified` reservado, criterio de salida completo, `RF-3.01`, `RF-4.04`, `RN-03`/`display_name`, porcentaje de vínculo); añadidos `RF-0.10` y `RF-0.11` |
| 1.3 | 20-dic-2026 | **CI verde en las 3 plataformas** (`RF-0.01`) + `matrix-binaries`. Gate de presupuesto a escala completa (§9.4): debounce del camino de eventos (ventana de silencio final + max-wait 60 s) y prober con caché de identidad (CPU reposo 0.13 %→0.00 %). **Decisiones del propietario**: cap de CPU en tormenta (red de seguridad) 2.0 %→3.0 % y umbral de línea base débil 0.05 %→0.30 % (§15.1). Fixes de CI (pasos de install posix, datadir XDG de macOS §2.0, referencias de nombres de test §13). Dos bugs de fricción de primer arranque en Windows (cold path: datadir de hash.key + aviso falso de manifests.d). Limitaciones/RNF actualizados (mediciones en 3 plataformas). Migración a inglés del código (producción + salida al usuario 100 %; tests ~2/3) |
| 1.4 | 31-dic-2026 | **Estado al corte tras ~2 semanas de pruebas internas (desde 2026-12-15)**: Etapa 0 sigue vigente, carril de validación externa sin iniciar (0 fichas de cohorte; la síntesis de las dos semanas no cambia el orden de etapas). Hito 1 ampliado con **Antigravity** (v1.19: jsonl_brain, título/ubicación LOCAL-ONLY, subagentes y estados de turno reales) y **Codex** (v1.20: `jsonl_rollout` sobre `~/.codex`, subagentes, estados `task_started/task_complete`, título LOCAL-ONLY desde `state_5.sqlite`, fixture 0.180.0 + hash `ed3ed915…`, `.jsonl.zst` omitido) y **descubrimiento de definiciones** (v1.18–v1.20: `sources.toml`, AGENTS/SKILLS, agentes TOML `.codex/agents`). Convención de etiqueta local `<proyecto> · <agente-o-subagente> - <id-corto>` (v1.20). Matriz de capacidades añade la columna Codex. Pendientes de Etapa 0: release descargable, soak de una semana en dos máquinas, canal público y validación externa (10 entrevistas + 5 instalaciones) |
