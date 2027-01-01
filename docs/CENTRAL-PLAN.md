# Plan de trabajo conjunto — Scout ↔ Central

| | |
|---|---|
| **Versión** | 1.0 |
| **Fecha** | 31 de diciembre de 2026 |
| **Base** | `CENTRAL-ACUERDO.md` v1.0 (decisiones D-01 a D-07) |
| **Alcance** | Fases, entregables por equipo, criterios de salida y dependencias. La semántica del contrato está en `CENTRAL-ACUERDO.md`; este documento solo organiza la ejecución. |

---

## 1. Reglas de ejecución

- **Cada fase termina con algo demostrable** (test de aceptación ejecutado por la CI o demo repetible), no con "código escrito".
- **Ninguna funcionalidad de la central se diseña contra un contrato no publicado.** Primero el tipo y el fixture en el módulo; después servidor y nodo.
- **La UI de tareas se construye contra el simulador** hasta que la fase 3 esté aceptada. Ninguna tarea fuera del catálogo acordado (`observer.reconcile_now`, `observer.config.patch`; D-01).
- **La CI de ambos equipos ejecuta `contracttest`** contra la misma versión etiquetada del módulo. Un cambio incompatible sin nueva `wire_version` bloquea la integración.
- **Definición de hecho de cada entrega**: fixtures nuevos para el comportamiento (válidos e inválidos); `contracttest` verde en ambos CI; canario de privacidad verde si el dato cruza la red o es un resultado de tarea; documentación de estado actualizada; evidencia de aceptación adjunta (salida de test o grabación corta de la demo).
- **Sin trabajo especulativo**: lo que no esté en esta lista (más tareas, display_name, RLS, agrupación entre nodos) está diferido en la §6 del acuerdo.

---

## 2. Resumen de fases

| Fase | Entrega | Dueño principal | Desbloquea |
|---|---|---|---|
| **0** | Acuerdo firmado y esqueleto del módulo | Conjunto | Nada en ejecución; evita retrabajo |
| **1** | Contrato completo v1, fixtures, firma, alta | Scout (módulo y nodo) + Central (auth) | Ingesta, autenticación de nodos, simulador, pruebas de contrato |
| **2** | `instance_id`, `outbox_id`, acuses, huecos, latido | Scout (nodo) + Central (ingesta y liveness) | Flota real visible, estados y huecos correctos |
| **3** | Buzón, long-poll y los dos tipos de tarea | Scout (nodo) + Central (servidor y UI) | Tareas de punta a punta y su UI |
| **4** | CLI completa, doctor, desinstalación y release | Scout (producto) + Central (operación) | Uso real por usuarios |

---

## 3. Fase 0 — Acuerdo y esqueleto

**Objetivo.** Que ambos equipos trabajen contra el mismo texto y el mismo repositorio.

- **Conjunto**: revisión y firma de `CENTRAL-ACUERDO.md` y de este plan; confirmar idioma de trabajo del módulo (inglés para código/fixtures, como el resto de Scout) y lista nominal de revisores de contrato de cada lado.
- **Scout**: crear el repositorio/módulo `github.com/mirlum/scout-contract` con `go.mod`, esqueleto de paquetes `contract`, `eval`, `contracttest`, licencia MIT y CI mínima; publicar la convención de etiquetas.
- **Central**: verificar que puede importar el módulo vacío desde su CI y que su repositorio no duplica tipos.

**Criterio de salida.** Acuerdo y plan aprobados por ambos responsables; módulo importable desde los dos repositorios; revisores de contrato designados.

---

## 4. Fase 1 — Contrato, firma y alta

**Objetivo.** Congelar `wire_version` 1 completo (aunque el nodo aún no implemente outbox, latido ni tareas) y tener alta y autenticación funcionando de punta a punta.

### Scout

- **Módulo `scout-contract`**, primer corte revisable etiquetado **`v0.0.2`**, con todo el contrato de cable: alta, latido, lote de outbox, long-poll, tarea, resultado, errores, cabeceras y vectores de firma; constantes de límites (8 KiB/ítem, 256 ítems, 1 MiB de cuerpo, ventana ±300 s, ventana de deduplicación [30, 366] días) y umbrales por defecto; catálogo v0 con esquemas de argumentos y resultados de los dos tipos; `eval` v1 (liveness, frescura, clasificación de outbox y huecos, ciclo de vida de tareas, deriva de revisión); `DecodeStrict` (rechaza campos desconocidos, claves duplicadas y datos sobrantes) y `MarshalWire` (sin escape HTML).
- **Fixtures válidos e inválidos por versión** y `contracttest` para todas las operaciones, incluida la cadena canónica de firma como vectores exactos; casos de lote vs ítem (sobre inválido frente a ítem inválido dentro de lote válido), truncado con sus tres formas canónicas y mezclas inválidas, y campos desconocidos/claves duplicadas en todos los mensajes.
- **Lado nodo**: par Ed25519 y `key_id`, almacenamiento de clave fuera de `buffer.db` con permisos de usuario, firmador/verificador de peticiones y respuestas, verificación de ventana y nonce, fijado de claves de la central, cliente de alta con prueba de posesión y manejo del token sin registrarlo; `central enroll` mínimo usable en desarrollo.
- **Herramientas**: `scout central simulate` (central falsa en loopback) y `scout-simnode` en el repositorio del contrato (nodo falso para la central).
- **Build preliminar** con el protocolo y **versión mínima de Scout** publicada junto con la etiqueta del módulo.
- **Canario de red**: extender el canario a los bytes de las peticiones de alta y latido que ya existan.

### Central

- Esqueleto del servidor HTTPS con el modelo de errores firmado y el middleware de verificación (firma, ventana, nonce, versión).
- **Alta**: validación de token de un solo uso, caducidad, ligado a inquilino y grupo, prueba de posesión, emisión de `node_id`, respuesta con claves de la central, límites, intervalo de latido, versión mínima y hora. Token nunca en logs.
- Esquema inicial con `tenant_id` y `group_id` en identidad y datos; filtrado por aplicación en toda consulta (sin RLS; D-03). Almacén de nodos, claves, tokens e instancias.
- `contracttest` en su CI y pruebas contra `scout-simnode`.

### Criterios de salida

1. Central y nodo importan **la misma versión etiquetada** del módulo (comprobable en `go.mod` y en CI).
2. Un mismo fixture evaluado por `eval` produce **el mismo estado** en los tests de ambos lados.
3. La central rechaza firma inválida, timestamp fuera de ventana y nonce reutilizado, con códigos distintos y sin efectos laterales.
4. Token caducado, ya usado o de otro grupo/inquilino es rechazado; un alta válida emite `node_id` y fija claves.
5. Dos altas desde el mismo hostname producen **dos `node_id` distintos** (probado con `simnode`).
6. `simnode` completa alta y latido contra la central real; un nodo de prueba completa alta contra `simulate`.
7. El acuerdo incluye ya la versión mínima de Scout y la build preliminar está publicada para integración.

**Desbloquea.** Ingesta, autenticación de nodos, simulador de nodo, pruebas de contrato en ambos CI.

---

## 5. Fase 2 — Instancia, outbox, acuses y latido

**Objetivo.** Flota real visible con estados y huecos correctos, y transporte confiable aunque la central caiga durante días.

### Scout

- **Migración de buffer**: `instance_id` en `meta` (generado también al migrar buffers existentes), contador persistente de `outbox_id`, backfill de filas existentes en orden, `acked_at`/resultado terminal, tabla local de rangos descartados que sobrevive a la poda. Normaliza las filas antiguas de `sync_outbox` que llevaban `attrs_truncated` y `__truncated__` (sin `bytes`) a la forma canónica `attrs_truncated: true` sin `__truncated__`; la forma antigua ya no es válida para el contrato.
- **Emisor de outbox**: lotes según límites (mínimo entre los propios y los anunciados por la central), push firmado, manejo de resultado por ítem (`accepted`/`duplicate`/`rejected` + `retryable`): fallo de sobre se reempaqueta o se registra, ítem inválido es terminal y el resto sigue; reintento con backoff y jitter, terminal solo tras acuse durable, poda solo de confirmados, permanente que no atasca la cola, marca de agua como prefijo contiguo. No reenvía un ítem cuya edad supera `dedupe_window_ms`; si sigue sin confirmar lo descarta y lo declara como rango.
- **Registro de descartes**: retención y tope de disco registran el rango en la misma transacción que borra; consolidación de rangos; reenvío en latido hasta confirmación de la central.
- **Latido**: programador en el daemon residente, cadencia fija con jitter, todos los campos de §3.4 del acuerdo, independiente del estado del canal de tareas.
- **Robustez**: reintento del lote completo ante `429/5xx`, corte en `413` anunciado por la central, desfase de reloj, `instance_superseded`.

### Central

- **Recepción de outbox**: límites antes de decodificar (cuerpo por `Content-Length`/conteo de bytes; ítem antes de parsear `payload`), deduplicación por `(node_id, instance_id, outbox_id)` con ventana ≥ retención del nodo + margen, resultado por ítem firmado, marca de agua, almacenamiento idempotente.
- **Instancias**: una activa por nodo; nueva instancia del mismo nodo marca la anterior `superseded` con su cola no confirmada visible como pérdida/desconocida; rechazo de la vieja con `instance_superseded`.
- **Latido y liveness**: ingesta de latidos y rangos descartados; estados `unreachable` / `no_fresh_samples` (`no_samples_yet`/`stale`) / `healthy` calculados con `eval` y reloj inyectado; vista y API de flota, instancias, huecos y capacidades anunciadas.
- `simnode` ampliado con escenarios de caída, duplicados, huecos, límites y desfase de reloj.

### Criterios de salida

1. **Central caída varios días y luego disponible**: sin duplicados en la central; el nodo poda solo lo confirmado; los rangos descartados por retención/tope de disco aparecen como hueco visible (probado con retención acortada en test).
2. **Evento venenoso y sobre**: un ítem inválido dentro de un lote válido recibe rechazo permanente por ítem y el resto se acepta; un sobre ilegible, con más de 256 ítems o cuerpo excedido se rechaza entero sin efecto. La marca de agua no queda atascada y los mensajes con campos desconocidos o claves duplicadas se rechazan en ambos lados.
3. **Caída entre envío y acuse**: al reintentar, la central responde `duplicate`, no aplica dos veces y el nodo marca terminal.
4. **Liveness**: con latidos y muestras, la central distingue nodo desconectado (sin latido en ventana), daemon vivo sin muestras frescas y nodo sano; los tres casos salen de fixtures de `eval` idénticos en ambos lados y de una prueba de integración.
5. **Recrear `buffer.db`** conserva `node_id` y crea instancia nueva: la anterior queda `superseded` y su cola no confirmada visible como pérdida/desconocida. **Reinstalar con purga** crea nodo nuevo y el histórico del anterior sigue intacto.
6. Límites: cuerpo o ítem por encima del máximo se rechazan con `413` antes de decodificar; el nodo reempaqueta y progresa.
7. El latido contiene todos los campos exigidos (versiones, arranque, última muestra, estado del outbox, capacidades habilitadas, revisión de configuración).

**Desbloquea.** Flota real visible, estados y huecos correctos, base para tareas y UI.

---

## 6. Fase 3 — Buzón de tareas y ejecución

**Objetivo.** Tareas de punta a punta con los dos tipos del catálogo, sin efectos parciales y con la UI construida contra el simulador hasta esta aceptación.

### Scout

- **Buzón persistente** con la máquina de estados del acuerdo; `task_id` como clave; verificación de firma de la central, caducidad, tipo/versión y capacidad habilitada antes de persistir o ejecutar; allowlist local vacía por defecto y activación explícita.
- **Cliente long-poll** separado del latido: espera, 204, backoff y jitter; independiente de la cadencia del latido.
- **Ejecutores**:
  - `observer.reconcile_now` v1: solicitud al daemon residente con coalescencia de pendientes; resultados que comparten la ejecución con `coalesced`; una petición posterior al fin dispara otra reconciliación.
  - `observer.config.patch` v1: lista blanca y validación completa (tipos, rangos, reglas cruzadas) antes de escribir; `if_revision`; escritura atómica; revisión nueva y `last_applied_task_id` en el mismo punto de commit; reintento de la misma tarea devuelve la misma revisión sin reescribir; resultado con la revisión resultante.
- **Resultados**: persistir antes de subir, reintentar hasta 2xx, tratar 200/409, tamaño ≤ 8 KiB, mensaje corto redactado, sin datos prohibidos.
- **Configuración**: claves para URL/credencial de central y allowlist de tareas (definidas en el contrato de configuración de la fase), validación estricta como el resto de `scout.toml`.
- `simnode` y `simulate` ampliados con tareas; canario extendido a resultados de tareas y a los bytes de las respuestas de tareas.

### Central

- **Creación y auditoría de tareas**: solo tipos del catálogo, solo sobre nodos que anuncian la capacidad habilitada; firma del sobre; caducidad por defecto acordada; estados y auditoría de quién pidió qué.
- **Long-poll** con espera y reoferta hasta resultado terminal o caducidad; **endpoint de resultado** idempotente por `task_id` (mismo cuerpo → 200; distinto → 409); validación de tamaño y esquema de `data`.
- **UI de tareas** (se pasa del simulador a la implementación real al aceptar esta fase) y **vista de deriva** revisión deseada vs. revisión aplicada del latido.

### Criterios de salida

1. Tarea enviada a un nodo apagado se ejecuta **una sola vez en efecto** cuando vuelve dentro de su vigencia; una entrega duplicada devuelve el resultado guardado sin reejecutar.
2. Tarea caducada antes de entregar o de ejecutar → `rejected/expired` terminal, sin efecto, reportado a la central.
3. Firma inválida, tipo desconocido, versión no soportada, tipo no habilitado o argumentos inválidos → rechazo sin efecto parcial; en `config.patch` el archivo y la revisión quedan intactos.
4. `config.patch`: escritura atómica y sin doble incremento de revisión ante reintento/caída entre escritura y registro; `if_revision` en conflicto no escribe; el latido refleja la revisión resultante; un cambio local posterior se ve como deriva.
5. `reconcile_now`: N tareas pendientes producen una reconciliación; todas reciben resultado coherente; una tarea tras terminar dispara una nueva.
6. Central caída después de ejecutar: el resultado sobrevive a reinicio del nodo y se reintenta hasta acuse; nunca se reejecuta la tarea.
7. Con la allowlist vacía el nodo no anuncia ni acepta tareas.
8. Un fallo del long-poll no altera la cadencia de latidos, y las tareas nunca viajan en el latido.

**Desbloquea.** Tareas de punta a punta y su UI; inicio de uso real en fase 4.

---

## 7. Fase 4 — CLI, doctor, desinstalación y release

**Objetivo.** Que una persona real instale, se dé de alta, opere y se dé de baja sin ayuda del equipo.

### Scout

- **CLI**: `scout central enroll --url … --token …`, `scout central status`, `scout central leave`, con mensajes accionables para cada código de error; token nunca en salida ni logs; conducta definida si ya hay alta (rechazar salvo `leave`/`--replace` explícito). `leave` **no llama a la central**: borra localmente credencial y clave del nodo y deja de sincronizar; el buffer se conserva, y la revocación en la central sigue siendo acción del operador.
- **`doctor`**: comprueba configuración central, conectividad y autenticación (sin imprimir token), desfase de reloj, permisos de la clave, allowlist de tareas, pendientes de outbox y resultados; `doctor --privacy` confirma que no sale nada prohibido.
- **Desinstalación**: `uninstall` sin purga conserva datos, clave y credencial (reinstalar mantiene el nodo); `--purge-data` elimina también la clave y avisa de que un alta posterior será un nodo nuevo.
- **Release**: notas, versión mínima y compatibilidad `wire_version` publicadas, actualización de `HANDOFF-CENTRAL.md`/`PRODUCT.md`/`DESIGN.md` con la referencia a este acuerdo, canario completo y build verificada en Windows/macOS/Linux.

### Central

- **Emisión de tokens** (caducidad, un solo uso, inquilino y grupo) y su UI de administración; **revocación** de nodos y claves; gestión de nodos, instancias y grupos; aplicación de la versión mínima; runbook de rotación de clave de la central; documentación de despliegue.
- **Prueba de aceptación de usuario** con Scout instalado de verdad en una máquina limpia: instalar → alta → flota visible → tarea → deriva → `leave`/revocación → desinstalar.

### Criterios de salida

1. Demo completa de usuario en máquina limpia con evidencia adjunta.
2. `doctor` y `doctor --privacy` en verde tras alta, y con diagnóstico claro cuando la central no responde o el reloj está desfasado.
3. `leave` deja de enviar de inmediato y borra credencial/clave; la central deja de aceptar el nodo revocado.
4. Release publicado con versión mínima de Scout y rango de `wire_version` soportado; ambos CI ejecutando `contracttest` contra la misma etiqueta.

---

## 8. Riesgos y mitigaciones

| Riesgo | Mitigación |
|---|---|
| Cambios de contrato después de la fase 1 encarecen ambos lados | Congelar todo el cable en fase 1, aunque el nodo implemente después; cambios solo por versión y con revisión conjunta. |
| La central se bloquea esperando al nodo | Módulo completo, fixtures, `simnode` y `simulate` desde la fase 1; la central avanza contra ellos. |
| Alcance del nodo (red, criptografía, mutación de configuración) se desborda | Sin tipos de tarea extra ni transporte alternativo; cortes verticales por fase con criterios de salida verificables. |
| Clave de nodo o token expuestos | Permisos de usuario, fuera de `buffer.db`, nunca en logs/export, canario de red, vectores de firma y pruebas de replay. |
| Se asume aislamiento multiinquilino que no existe | D-03 escrita en el acuerdo: un inquilino por despliegue, filtrado por aplicación, sin RLS; RLS solo si hay despliegue compartido, con pruebas de aislamiento. |
| Migración de buffers existentes pierde filas o secuencia | Backfill de `outbox_id` probado con fixture de buffer 1.8; aceptación de la fase 2 sobre datos migrados. |
| UI de tareas condiciona el contrato | UI contra simulador hasta la aceptación de la fase 3; catálogo cerrado por D-01. |

---

## 9. Lo que se termina de fijar en la revisión de la fase 1

El acuerdo fija semántica, límites y decisiones. Al publicar el módulo `v0.0.2` se congelan además: nombres exactos de rutas, campos y cabeceras; envoltura JSON exacta de error y de cada mensaje; lista final de fixtures por operación; valores por defecto de caducidad de token y de tarea (la central puede anunciarlos); y el detalle de los esquemas de argumentos y resultados de los dos tipos de tarea. Nada de esa lista puede contradecir `CENTRAL-ACUERDO.md`; si lo hace, se discute primero allí.
