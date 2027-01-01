# Acuerdo Scout ↔ Central — decisiones, contrato de interfaz y propiedad

| | |
|---|---|
| **Versión** | 1.0 |
| **Fecha** | 31 de diciembre de 2026 |
| **Estado** | Decisiones de producto cerradas; pendiente de revisión conjunta de ambos equipos |
| **Partes** | Equipo Scout (nodo y módulo de contrato) · Equipo Central (servidor, operación y UI) |
| **Alcance** | Interfaz observable Scout ↔ Central, decisiones cerradas, política de compatibilidad y propiedad. No prescribe la implementación interna de la central ni el esquema interno de Scout. |
| **Relacionados** | `HANDOFF-CENTRAL.md` (estado real de Scout), `PRODUCT.md` (`RN-01`, `RN-03`, `RN-04`, `RN-08`, `RN-12`; Etapa 4), `CENTRAL-PLAN.md` (plan de trabajo) |

---

## 1. Principios y alcance

- **Frontera estricta.** La central no lee `buffer.db`, no asume tablas internas ni escribe en el datadir. Scout no asume el esquema de la central. Lo que cada lado necesita del otro se pide como interfaz observable, no como implementación.
- **Todo saliente y opt-in.** Scout no abre puertos de escucha (`RN-12`); el producto local funciona completo sin central (`RN-01`). La central nunca inicia conexiones hacia el nodo.
- **Privacidad por diseño.** Solo viajan datos ya considerados compartibles. Nunca contenido de conversaciones, prompts, argumentos de herramientas, rutas en claro, nombres internos de sesión, `hash.key` ni credenciales (`RN-03`, `RN-04`). Las tablas LOCAL-ONLY quedan fuera.
- **Operaciones remotas tipadas.** Catálogo cerrado de tareas, argumentos validados contra el contrato, lista blanca local vacía por defecto (`RN-08`). Nada de cadenas de shell.
- **Una sola fuente de reglas.** El módulo de contrato (tipos, `eval`, fixtures y suite de contrato) es el mismo que importan ambos equipos. Ninguno duplica ni forkea tipos.
- **Etapa 4 activada.** Este acuerdo es la decisión explícita que `PRODUCT.md` exige para entrar en la Etapa 4. No relaja ninguna regla `RN`; el producto local sigue siendo autónomo.

---

## 2. Decisiones cerradas

| ID | Decisión | Consecuencias |
|---|---|---|
| **D-01** | **Catálogo inicial: exactamente dos tipos**, `observer.reconcile_now` y `observer.config.patch`. La lista blanca de tipos habilitados en el nodo está **vacía por defecto** y se activa explícitamente. | El latido anuncia solo capacidades habilitadas; la central no ofrece tareas que el nodo no anunció. Ninguna tarea nueva sin entrada previa en el catálogo con argumentos tipados y su regla de idempotencia. |
| **D-02** | **`display_name` fuera de la v0.** El alias de una máquina es un dato de la central (`node_label` o equivalente) que gestiona el operador; Scout no lo recibe ni lo envía. | No confundir con el `display_name` de Scout (basename del proyecto + id corto), que sigue siendo la excepción ratificada de `RN-03` solo para la salida local (`--json`/export con política) y no viaja a la central. Enviarlo algún día exige cambio de contrato y de política, con opt-in explícito. |
| **D-03** | **Un inquilino por despliegue; sin RLS en v0.** `tenant_id` y `group_id` existen en la identidad y en el modelo de la central desde el día 1, con filtrado por aplicación en toda consulta. | **No se construye RLS ahora**: con un solo inquilino por despliegue no aporta aislamiento real y añade disciplina y pruebas. RLS (y sus pruebas de aislamiento) solo se añade si algún día un despliegue se comparte entre inquilinos. Desviación consciente de la propuesta original, registrada aquí para que no se descubra tarde. En v0 cada nodo pertenece a un inquilino y un grupo. |
| **D-04** | **Long-poll saliente como único canal de entrega de tareas, separado del latido.** El latido mantiene cadencia fija (~30 s) y nunca lleva tareas. Un fallo del canal de tareas no altera la liveness. | El long-poll espera hasta ~25–30 s; si no hay tareas responde 204. Los resultados se suben por un endpoint idempotente por `task_id`, también separado del outbox de muestras. |
| **D-05** | **El contrato de cable tiene nombre y versión propios** (`wire_version`, entero; p. ej. `1`), distintos del `contract_version` del `--json` local de Scout y del `schema_version` del buffer. Vive en el módulo Go `github.com/mirlum/scout-contract`, solo biblioteca estándar, propiedad de Scout. | La central importa el módulo; no copia tipos. Cambios de contrato con revisión conjunta y CI de ambos equipos en verde. |
| **D-06** | **Propiedad.** Scout: módulo de contrato, todo el lado nodo (identidad, firma, alta, outbox, latido, buzón, ejecutores, `simulate`, `simnode`, canario) y su CLI/doctor. Central: servidor, persistencia, verificación de firma con el módulo, emisión y revocación de tokens, catálogo operado, auditoría y UI. | Cada equipo decide su implementación interna. Los cambios compatibles pueden proponerse desde cualquiera de los dos lados; los que rompen exigen nueva `wire_version`. |
| **D-07** | **Orden y versión mínima.** El orden de entrega es el de `CENTRAL-PLAN.md` (fases 0–4). La versión mínima de Scout que soporta el contrato se declara al cerrar la fase 1, junto con la primera etiqueta del módulo y una build preliminar. | La central la aplica en el alta y en cada petición; el latido informa la versión del binario para que la flota sea auditable. |

### 2.1 Redacción acordada de la idempotencia de `observer.reconcile_now`

`reconcile_now` es idempotente **por coalescencia**, no porque repetirla "no haga nada": las peticiones pendientes o concurrentes se atienden con una sola reconciliación; una petición que llega después de que la anterior terminó **sí** programa una reconciliación nueva. Esta frase es la que va en el catálogo y en los fixtures.

---

## 3. Contrato de cable (`wire_version` 1)

La semántica es normativa aquí; los nombres exactos de campos, rutas y cabeceras se fijan en el paquete `contract` al cerrar la fase 1. Los límites y umbrales por defecto son parte del contrato.

### 3.1 Transporte y modelo de errores

- HTTPS obligatorio (HTTP solo en loopback para `simulate`/tests). JSON UTF-8, un objeto por petición y respuesta, sin compresión en v1. Todas las peticiones y respuestas van firmadas.
- **Decodificación y serialización estrictas.** Todo mensaje se decodifica con `contract.DecodeStrict`: objeto en la raíz, sin campos desconocidos (también anidados), sin claves duplicadas a ningún nivel y sin datos sobrantes. Los campos desconocidos dentro de `payload`, `args` o `data` los rechazan sus validadores (`ValidateSamplePayload`, `ValidateTaskArgs`, `ValidateTaskResult`), que usan el mismo escaneo de duplicados. Todo mensaje se serializa con `contract.MarshalWire` (JSON compacto sin escape HTML y sin salto final), para que los bytes de `args` firmados viajen intactos. Consecuencia de compatibilidad: añadir un campo a un mensaje existente exige nueva `wire_version` (§4).
- Operaciones y métodos: **alta** `POST /v1/enroll`, **latido** `POST /v1/nodes/{node_id}/heartbeat`, **push de outbox** `POST /v1/nodes/{node_id}/outbox`, **long-poll de tareas** `POST /v1/nodes/{node_id}/tasks/poll`, **resultado de tarea** `PUT /v1/nodes/{node_id}/tasks/{task_id}/result` (idempotente por `task_id`), **rotación de clave de nodo** `POST /v1/nodes/{node_id}/key-rotation`. Las rutas exactas viven en el paquete `contract`.
- **Errores en dos niveles.**
  - HTTP: cuerpo `{error: {code, message, retryable, retry_after_ms?}}`, respuesta firmada también cuando es error. `401/403` de autenticación no se reintentan sin rotar clave o volver a darse de alta; `429/5xx` se reintentan con backoff y jitter; `413` de lote indica al nodo reempaquetar más pequeño (no es fallo del ítem).
  - Por ítem (dentro de un 200 de lote o un resultado de tarea): `{status, retryable, code?, message?, retry_after_ms?}`. **El cliente decide por el booleano `retryable`, no por el código**, para que códigos nuevos no rompan a receptores viejos. `message` es corto, redactado, nunca texto libre con datos del host.
- Códigos iniciales (el contrato puede añadir más dentro de la misma `wire_version`): `enroll_token_invalid`, `enroll_token_expired`, `enroll_token_used`, `signature_invalid`, `timestamp_out_of_window`, `nonce_reused`, `key_unknown`, `key_revoked`, `node_revoked`, `wire_version_unsupported`, `instance_superseded`, `batch_too_large`, `item_too_large`, `payload_too_large`, `bad_request`, `unknown_kind`, `malformed_item`, `task_expired`, `task_unknown_type`, `task_unsupported_version`, `task_args_invalid`, `revision_conflict`, `rate_limited`, `internal_error`, `unavailable`.
- **Ordenación y tiempo.** Los lotes salen en orden de `outbox_id`; la central tolera llegadas fuera de orden y huecos. El orden semántico lo da el `ts` de cada evento, no la llegada.

### 3.2 Identidad, alta, firma y claves

- **`node_id`**: emitido por la central, opaco y único en el inquilino (nunca derivado del hostname). Scout no envía hostname ni `host_id`. Dos equipos con el mismo hostname son dos nodos distintos porque cada alta emite un `node_id` nuevo.
- **Clave de nodo**: par Ed25519 generado en el nodo. La clave privada nunca sale de él; se guarda en el datadir **fuera de `buffer.db`** (p. ej. `<datadir>/central/`), con permisos de usuario, y nunca se registra, exporta ni incluye en backups lógicos. `key_id` = huella SHA-256 de la clave pública.
- **`instance_id`**: aleatorio de 128 bits por instalación del buffer, persistido en `meta` dentro de `buffer.db`; estable entre reinicios y nuevo si se recrea la base. La primera migración de un buffer existente lo genera.
- **Separación de vidas.** Borrar o recrear `buffer.db` conserva nodo y clave → **mismo nodo, instancia nueva**. Desinstalar con purga de datos (o borrar el datadir) elimina la clave → volver a darse de alta crea **nodo nuevo**. El histórico del nodo anterior no se toca.
- **Una instancia activa por nodo.** Cuando un mismo `node_id` aparece con un `instance_id` nuevo, la central marca la instancia anterior como `superseded` y su cola no confirmada queda visible como perdida/desconocida (nunca se borra ni se pisa). Peticiones posteriores de la instancia vieja se rechazan con `instance_superseded` (permanente). Copiar el datadir a otra máquina duplica identidad y no está soportado.
- **Alta.** `scout central enroll --url … --token …`. El token es de un solo uso, con caducidad y ligado a inquilino y grupo. La petición lleva clave pública, prueba de posesión, versiones (binario, esquema del buffer y `wire_version`) e `instance_id` si ya existe buffer. La respuesta lleva `node_id`, claves públicas de la central (que el nodo fija), `tenant_id`/`group_id` opacos, límites, intervalo de latido, versión mínima de Scout y hora de la central. El token nunca se registra. El alta no exige buffer; la instancia se vincula en el primer latido si aún no existía.
- **Firma de peticiones.** Cadena canónica con separación de dominio, fijada byte a byte en el contrato:
  `scout-req-v1`, método, ruta, `wire_version`, `node_id`, `instance_id`, `key_id`, timestamp Unix en ms, nonce aleatorio de 128 bits, SHA-256 hex del cuerpo. Cabeceras: `X-Scout-Wire`, `X-Scout-Node`, `X-Scout-Instance`, `X-Scout-Key-Id`, `X-Scout-Timestamp`, `X-Scout-Nonce`, `X-Scout-Signature`.
- **Alta** firmada con dominio propio `scout-enroll-v1`: incluye el SHA-256 del token (el token va solo en `Authorization: Scout-Enroll …`), `wire_version`, `instance_id`, `key_id`, timestamp, nonce y hash del cuerpo.
- **Respuestas firmadas** por la clave de la central con dominio `scout-resp-v1`: incluye código HTTP, nonce de la petición, timestamp, `key_id` y hash del cuerpo. El nodo verifica firma, ventana y nonce antes de procesar, en especial tareas y acuses.
- **Ventana y replay**: ±300 s. La central recuerda nonces al menos una ventana y rechaza repeticiones con `nonce_reused`. Devuelve su hora para diagnóstico de desfase de reloj.
- **Rotación de clave de nodo**: el nodo genera par nuevo y envía la petición firmada por clave vieja **y** nueva (doble firma). La central cambia la clave de forma atómica y revoca la vieja. Clave perdida o comprometida: revocación por el operador y nuevo alta.
- **Rotación de clave de central**: la central anuncia la clave siguiente firmada por la vigente; los nodos guardan el conjunto de claves fijadas y aceptan ambas durante el solape; las respuestas llevan `key_id` y un `key_id` desconocido se rechaza. La retirada de la vieja se anuncia igualmente firmada.
- **Revocación y baja**: la central comprueba en cada petición si el nodo o la clave están revocados; devuelve `node_revoked`/`key_revoked` permanentes. Ante ellos el nodo deja de enviar y pide un alta nueva. **`scout central leave` no llama a la central**: el nodo borra localmente su alta y su clave (el buffer se conserva) y deja de enviar; la revocación efectiva en la central es acción del operador. La central y su UI no deben esperar ninguna notificación del nodo al hacer leave.

### 3.3 Outbox, lotes y acuses

- **`outbox_id`**: entero de 64 bits asignado por el nodo al insertar, estrictamente creciente dentro de la instancia, nunca reutilizado, con contador persistente propio (no el `AUTOINCREMENT` de `samples`). Sobrevive a la poda. `sync_seq` se conserva como referencia opcional del evento; nunca es clave de transporte. Varios eventos pueden referenciar el mismo `sync_seq`.
- **Deduplicación en la central por `(node_id, instance_id, outbox_id)`**. Un reenvío del mismo ítem devuelve el mismo resultado (`accepted`/`duplicate`, o el mismo rechazo permanente) sin volver a aplicar efecto. La central anuncia `dedupe_window_ms` en el alta, acotado a **[30 días, 366 días]**. Semántica: la central garantiza la idempotencia de todo ítem recibido durante al menos esa ventana contada desde su primera recepción; el nodo **no reenvía** un ítem cuya edad (`ahora − ready_at`) supera `dedupe_window_ms` y, si sigue sin confirmar, lo descarta y lo declara como rango descartado (motivo `retention`). Con la retención por defecto de 30 días y el mínimo de 30 días de ventana, ningún reintento de un nodo conforme puede caer fuera de la ventana.
- **Formato de lote**: envoltura con `wire_version` e `items`; cada ítem `{outbox_id, kind, sync_seq?, payload}`. `payload` es el JSON del evento ya redactado (hoy, el `Sample` de `sync_outbox`).
- **Límites duros v1**, comprobados **antes de decodificar**: **8192 bytes** de JSON compacto UTF-8 por `payload` de ítem; **256 ítems** por lote; **1 MiB** de cuerpo HTTP. La central comprueba tamaño de cuerpo antes de parsear y tamaño bruto de cada ítem antes de decodificarlo.
- **Fallo de lote vs rechazo por ítem.** Son fallos de **lote** (sin efecto, respuesta HTTP de error sin resultados por ítem): sobre ilegible o con campos desconocidos/claves duplicadas (`400`), cuerpo por encima del máximo (`413 payload_too_large`), más de 256 ítems (`413 batch_too_large`), lista vacía o `outbox_id` no estrictamente creciente (`400 bad_request`). Con el sobre válido, cada ítem se valida por separado: un ítem inválido (payload > límite, `kind` desconocido, payload malformado, truncado con forma inválida, `outbox_id` 0) se responde en su posición como `rejected` con `retryable: false`, y **el resto del lote se procesa**; un evento venenoso no frena la cola. Un rechazo `retryable: true` indica que la central no aplicó efecto y el nodo reintenta el mismo `outbox_id`.
- **Los 8 KB son del payload completo, no solo de `attrs`** (hoy el límite recae sobre el JSON serializado del `Sample`). Formas válidas del payload, y solo estas tres: (1) sample completo; (2) sample sin `attrs` y con `"attrs_truncated": true` (sin `__truncated__` ni `bytes`); (3) marcador mínimo `{"__truncated__": true, "bytes": N}`. Cualquier mezcla (`attrs_truncated` con `__truncated__`, marcador con campos de sample, `__truncated__: false`, `attrs_truncated: true` con `attrs`) es inválida. Un ítem truncado válido se acepta; la central nunca intenta reconstruir el original. La migración de la fase 2 normaliza las filas antiguas de `sync_outbox` que llevaban `attrs_truncated` y `__truncated__` a la forma (2).
- **Resultado por ítem** en la respuesta del push: `accepted` | `duplicate` | `rejected` + `retryable`. `accepted`/`duplicate` son confirmaciones; `rejected` con `retryable: false` es terminal para el nodo (no lo reintenta, lo registra y sigue con el resto); `rejected` con `retryable: true` se reintenta con el mismo `outbox_id`.
- **`acked_at`, no `sent_at`.** El nodo solo marca terminal tras acuse durable (aceptado o rechazo permanente). Si cae entre el envío y el acuse, reenvía el mismo `outbox_id`; la central deduplica. `sent_at`/último intento queda, si existe, solo como diagnóstico.
- **Marca de agua**: mayor `outbox_id` tal que la central tiene resultado terminal para todos los ids recibidos ≤ ese valor y no falta ninguno sin declarar como descartado. El resultado por ítem es la autoridad para podar; la marca de agua solo poda prefijos contiguos confirmados. Un hueco nunca se infiere como confirmado: **solo es terminal si el nodo lo descartó y lo declaró**.
- **Rangos descartados.** Si la retención (30 días) o el tope de disco borran filas sin confirmar, el nodo registra en la misma transacción el rango `(from_outbox_id, to_outbox_id, reason: retention|disk_cap, discarded_at)` en una tabla local que sobrevive al borrado, consolida rangos adyacentes y los reenvía en cada latido hasta que la central los confirme en la respuesta (idempotente por rango). Un hueco es siempre visible. Los rechazos permanentes no son rangos descartados: la central ya los conoce por el acuse.
- **Migración de buffers existentes**: al migrar se crea `instance_id`, se añaden las columnas nuevas y se asignan `outbox_id` consecutivos a las filas actuales en su orden; `sync_seq` pasa a columna de referencia. Sin pérdida y sin envío previo.

### 3.4 Latido y liveness

- **Lo envía el daemon residente**, nunca la CLI. Cadencia por defecto 30 s con jitter; el fallo del long-poll no cambia la cadencia; ante central caída todos los canales usan backoff con jitter, capado, y se reanudan al primer éxito.
- **Contenido**: versión de binario, `wire_version`, `schema_version` del buffer, `instance_id`, hora de arranque del daemon, timestamp de la última muestra (vacío si aún no hay), estado del outbox (más antiguo pendiente, más reciente asignado, pendientes, rangos descartados sin confirmar), tipos y versiones de tarea **habilitados**, y revisión de configuración aplicada.
- **Estados derivados** por una función pura de `eval` con reloj y umbrales inyectados (sin `time.Now()` dentro), la misma en ambos lados. Valores por defecto: latido 30 s, ventana de inalcanzable `3 × intervalo + 15 s` (105 s), frescura `stale_after` 15 min.
  - `unreachable`: sin latido válido dentro de la ventana.
  - `no_fresh_samples`: latido fresco, pero sin muestra todavía o última muestra más vieja que `stale_after` (submotivo `no_samples_yet` o `stale`).
  - `healthy`: latido fresco y muestra fresca.
  - `revoked`/`left`/`superseded` son estados administrativos aparte; una instancia `superseded` nunca cuenta como sana, y su cola no confirmada queda visible como pérdida/desconocida.
- La central evalúa con su reloj. **Las entradas de `eval.Liveness` son horas de recepción de la central**, no las del nodo: `last_heartbeat_at_ms` es cuándo se recibió el último latido válido y `last_sample_at_ms` es cuándo se recibió la última muestra (no el `ts` de la muestra, que depende del reloj del nodo). El desfase del nodo está acotado por la ventana de firma y además una marca futura se normaliza a edad 0 (fresca en el momento de observarla, nunca sana por un tiempo ilimitado).

### 3.5 Buzón de tareas y ejecución

- **Habilitación local.** Lista blanca de tipos vacía por defecto, activada explícitamente en la configuración del nodo. El latido anuncia solo los tipos y versiones habilitados; la central solo ofrece esos; el nodo vuelve a comprobarlo. Tipo desconocido, versión no soportada o capacidad no habilitada → rechazo permanente sin efecto.
- **Sobre de tarea firmado por la central**: `task_id` opaco y único global, `type`, `version`, `args` tipados, `issued_at_ms`, `expires_at_ms`. La firma cubre `sha256` de los `args` en **JSON compactado con `json.Compact`**: quita espacio insignificante, pero no normaliza orden de claves, claves duplicadas ni escapes. Por eso las claves duplicadas se rechazan al decodificar y la central debe serializar el mensaje con `contract.MarshalWire` (sin escape HTML: `json.Marshal` convertiría `<`, `>`, `&` de los `args` y rompería la firma) y sellar con `contract.SignTask`. El nodo verifica firma de la central antes de persistir en el buzón; si está caducada al recibir o justo antes de ejecutar → terminal `rejected/expired`, sin efecto. La central reofrece la tarea en cada long-poll hasta recibir resultado terminal o caducidad; la duplicación es inofensiva.
- **Buzón persistente** con estados `received → executing → done(result) | rejected`. `task_id` es clave primaria. Entrega duplicada de una tarea terminal devuelve el resultado guardado; en curso se coalesce. El resultado se persiste antes de intentar subirlo y se reintenta hasta un 2xx.
- **"Una sola vez" = un solo efecto observable.** No se promete ejecución literal única ante caídas. Se garantiza con buzón durable, resultado guardado y una regla de idempotencia declarada por cada tipo: un reintento o una entrega duplicada no produce un segundo efecto.
- **Resultado**: subida idempotente por `task_id`; mismo cuerpo → 200, cuerpo distinto para una tarea ya terminal → 409. Estructura: `status` terminal, tiempos, `error_code`, `message` corto redactado (≤ 512 bytes, tratado como no confiable por la central) y `data` pequeña tipada por tipo. Límite de 8 KiB. Sin rutas, contenido ni secretos; cubierto por el canario.
- **Catálogo v0** (constantes, esquemas de argumentos y resultados en el módulo de contrato):
  - `observer.reconcile_now`, versión 1. Argumentos `{}`; campos desconocidos se rechazan. Efecto: pide al daemon residente una reconciliación inmediata. Idempotencia por coalescencia (§2.1): las tareas pendientes o concurrentes comparten el resultado de la siguiente reconciliación (`data.coalesced`), y una petición posterior a su fin dispara otra. Resultado con tiempos y `coalesced`.
  - `observer.config.patch`, versión 1. Argumentos `{if_revision?: uint64, patch: {clave: valor}}`. Lista blanca inicial: `thresholds.active_after`, `thresholds.stale_after`, `thresholds.tokens_warn`, `thresholds.tokens_critical`, `thresholds.cost_warn_usd`, `thresholds.cost_critical_usd`, `watcher.reconcile_interval`, `watcher.debounce`. Tipos, rangos y reglas cruzadas (p. ej. `active_after < stale_after`, `0` = umbral desactivado) son los del validador de configuración de Scout y quedan fijados en el contrato. El contrato solo puede comprobar las reglas cruzadas entre claves presentes en el parche; **el nodo valida además la configuración resultante completa** (p. ej. un `active_after` que supera el `stale_after` vigente) y rechaza con `task_args_invalid` permanente, sin escritura parcial, si el resultado no es válido. Cualquier clave fuera de la lista blanca o valor con tipo/rango inválido → `task_args_invalid` permanente, sin escritura parcial. La central envía siempre `if_revision` con la revisión del último latido; si viene y no coincide con la revisión vigente → `revision_conflict` permanente, sin escribir. Se valida todo antes de escribir; la escritura es atómica (sustitución por rename) y en el mismo punto de commit quedan la revisión nueva y el `task_id` aplicado, de modo que un reintento de la misma tarea reconoce `last_applied_task_id`, no reescribe y devuelve la misma revisión. El resultado devuelve la revisión resultante. El latido informa la revisión aplicada; la central compara con la deseada para detectar deriva. Añadir claves o cambiar tipos/reglas exige `observer.config.patch` versión 2.

### 3.6 Privacidad: qué viaja y qué no

- **Viaja**: identidad del nodo (`node_id`, `instance_id`, clave pública), versiones, latido (incluida la hora de arranque y la última muestra), eventos del outbox ya redactados, peticiones de tarea selladas por la central, resultados tipados, revisión de configuración y capacidades habilitadas.
- **No viaja**: hostname/`host_id`, `display_name`, `title`, `subagent`, `working_directory`, rutas o descripciones de definiciones, `hash.key`, prompts, contenido, argumentos de herramientas, credenciales, token de alta ni configuración completa (solo su revisión y los valores aplicados por patch).
- **`project_hash`** es HMAC con la `hash.key` local: no es comparable entre máquinas. La central lo guarda como opaco por nodo; no hay agrupación de proyectos entre nodos en v0. Hacerla exigiría una decisión de identidad de flota aparte.
- **Canario de privacidad extendido**: los secretos centinela sembrados en los tests de Scout no pueden aparecer en ningún byte enviado por la red (cuerpo y cabeceras) ni en resultados de tareas. Fixtures y `simulate`/`simnode` usan solo datos sintéticos.

---

## 4. Compatibilidad y versionado

- **Tres versiones distintas y explícitas**: `wire_version` (contrato de cable, entero), `contract_version` (salida `--json` local de Scout, no cambia por esto) y `schema_version` (buffer de Scout; solo se informa en el latido).
- **Cambios compatibles** (suben el minor del módulo Go, no cambian `wire_version`): código de error nuevo (el cliente decide por `retryable`, no por el código); fixture nuevo; tipo de tarea nuevo en el catálogo (siempre negociado por capacidades); versión nueva de un tipo de tarea (negociada por capacidades). Añadir claves o reglas a `config.patch` es una versión nueva de ese tipo de tarea (`observer.config.patch` v2).
- **Cambios que exigen nueva `wire_version`**: añadir, quitar o renombrar cualquier campo de un mensaje existente (la decodificación estricta rechaza campos desconocidos, así que ni siquiera un campo opcional nuevo es compatible con un receptor viejo); cambiar semántica o hacer obligatorio un campo opcional; cambiar la cadena canónica de firma; cambiar límites duros, constantes de tiempo/ventana o el formato del sobre; cambiar el significado de un valor de enum existente; retirar un tipo de tarea o una versión de tarea incompatible.
- **Soporte N y N−1**: ambos lados soportan la versión vigente y la anterior. La negociación ocurre en el alta y se confirma en cada respuesta; sin versión común se responde `wire_version_unsupported` (permanente, con mensaje accionable). La central anuncia sus versiones soportadas y la versión mínima de Scout. N−1 se mantiene hasta que no quede flota en N−1 y como mínimo 90 días desde la disponibilidad general de N.
- **Proceso de cambio**: propuesta en el repositorio del contrato → revisión de ambos equipos → fixtures válidos e inválidos por versión → CI de ambos en verde → etiqueta del módulo → cada lado adopta cuando pueda. La suite de contrato se ejecuta dentro del módulo y como dependencia en la CI de la central.

---

## 5. Módulo de contrato, fixtures y herramientas

- Repositorio/módulo `github.com/mirlum/scout-contract`, solo biblioteca estándar, sin dependencias del daemon ni de tipos `internal/` de Scout. Paquetes:
  - `contract`: tipos del cable, cabeceras, constantes de versión y límites, códigos de error, catálogo de tareas con esquemas de argumentos/resultados, vectores de firma y fixtures por versión (`testdata/<wire_version>/`, válidos e inválidos).
  - `eval`: reglas puras de estado con reloj y umbrales inyectados (liveness y frescura, clasificación de outbox/marca de agua/huecos, ciclo de vida y caducidad de tareas, deriva de revisión de configuración). Sin E/S ni reloj de sistema.
  - `contracttest`: arnés que recorre fixtures y vectores y compara con los resultados esperados; se ejecuta en la CI de ambos.
- **Herramientas de desarrollo** (fases 1–3, nunca en el camino de producción): `scout central simulate`, central falsa en loopback dentro del binario de Scout para probar el nodo, y `scout-simnode` en el repositorio del contrato, nodo falso para que la central pruebe su servidor sin depender de una instalación real. `simulate` solo escucha en loopback y solo tras ese subcomando explícito; el daemon normal sigue sin abrir puertos.
- **Numeración de versiones de Scout**: la numeración pública es **`0.0.x`** (tags `v0.0.N`); la numeración interna que aparece en el handoff (`v1.20`, etc.) no se usa para releases. La fuente de verdad de la versión mínima es este acuerdo.
- **Versión mínima de Scout**: **`v0.0.22`** (publicada; fases 1–4 completas: contrato, sync, tareas y CLI/doctor/desinstalación). `v0.0.21` fue la primera release con las fases 1–3. La central anuncia **`MinScoutVersion = "0.0.22"`** en la respuesta de alta y lo contrasta con la versión del binario en el latido. Importa `github.com/mirlum/scout-contract v0.1.1`.
- **Acceso al módulo**: `github.com/mirlum/scout-contract` es privado. La CI de la central necesita `GOPRIVATE=github.com/mirlum/*` y una credencial de lectura (PAT o deploy key) para resolver el repositorio; el corte revisable en uso es **`v0.1.1`** (corrige `eval.Watermark`; `v0.1.0` añadió los métodos HTTP normativos y las tareas en `scout-simnode`; `v0.0.2` fue el corte anterior). La CI/release de Scout no tiene esa credencial: lleva una copia exacta de `v0.1.1` en `third_party/scout-contract/` con un `replace` local en `go.mod`; la fuente de verdad sigue siendo el repo del módulo y el `replace` se retira cuando la CI de Scout tenga credencial de lectura.

---

## 6. Decisiones diferidas (explícitas, no olvidadas)

- Enviar `display_name` u otro dato de presentación del host a la central (cambio de contrato + política + opt-in).
- RLS y despliegue compartido entre varios inquilinos (solo si llega ese caso; vendrá con pruebas de aislamiento).
- Agrupación de proyectos entre nodos (requiere decidir identidad de flota para hashes; hoy `project_hash` no es comparable).
- Más tipos de tarea: primero entrada en el catálogo, args tipados y regla de idempotencia.
- Llavero del sistema operativo para la clave de nodo (v1: archivo con permisos de usuario).
- Recuperación de clave de nodo perdida sin crear un nodo nuevo (v1: revocar + alta nueva).
- Transporte distinto de HTTP long-poll (WebSocket, push) o compresión.
- Ceremonia operativa completa de rotación de clave de la central más allá del anuncio firmado con solape.

---

## 7. Gobierno de este documento

- Este acuerdo vive en el repositorio de Scout y se versiona. Cambiar una decisión de la §2 o la semántica de la §3 exige nueva versión del documento y, si toca el cable, nueva `wire_version` según la §4.
- Las decisiones de producto (D-01 a D-04) están cerradas por el responsable de producto; las técnicas se cierran en la revisión conjunta de la fase 1 y quedan congeladas en el módulo.
- Cualquier conflicto entre este documento y `PRODUCT.md` se resuelve primero en `PRODUCT.md`; ninguna decisión de aquí puede contradecir una regla `RN`.
