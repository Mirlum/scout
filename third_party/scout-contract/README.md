# scout-contract

Contrato de cable entre los nodos Scout y la central, propiedad del equipo Scout y consumido por ambos.

- **Solo biblioteca estándar.** Sin dependencias del daemon ni de tipos `internal/` de Scout.
- **`wire_version` 1** (entero). Es independiente del `contract_version` del `--json` local de Scout y del `schema_version` del buffer.
- La semántica acordada está en `docs/CENTRAL-ACUERDO.md` del repositorio de Scout; este módulo es la implementación normativa de tipos, constantes, firma, catálogo de tareas y fixtures.

## Paquetes

| Paquete | Contenido |
|---|---|
| `contract` | Tipos del cable, cabeceras, rutas, límites duros, códigos de error, catálogo de tareas (args/resultados), helpers de firma Ed25519, `DecodeStrict`, `MarshalWire` y `FixturesFS` con los fixtures embebidos de la versión. |
| `eval` | Reglas puras con reloj y umbrales inyectados: liveness/frescura, marca de agua del outbox, disposición de resultados por ítem, caducidad de tareas y deriva de revisión. Sin E/S ni `time.Now`. |
| `contracttest` | Arnés que recorre los fixtures (vectores de firma, mensajes válidos/inválidos y casos de `eval`). |
| `cmd/scout-simnode` | Nodo falso de desarrollo: alta con token de un solo uso y latidos firmados contra una central. No es un componente de producto. |

## Cómo lo usa la central

```go
import (
    "testing"
    "github.com/mirlum/scout-contract/contract"
    "github.com/mirlum/scout-contract/contracttest"
    "github.com/mirlum/scout-contract/eval"
)

func TestScoutContract(t *testing.T) { contracttest.Run(t) }
```

Fijad una versión concreta del módulo en `go.mod` (la misma que use el nodo). La suite también corre dentro del módulo:

```sh
go test ./...
```

Reglas de decodificación y serialización que ambos lados deben usar:

- **`contract.DecodeStrict(raw, &msg)`** para todo mensaje del cable: rechaza valores que no sean objeto, campos desconocidos (también anidados), claves duplicadas a cualquier profundidad y datos sobrantes. Los campos desconocidos dentro de `payload`, `args` o `data` los rechazan sus validadores (`ValidateSamplePayload`, `ValidateTaskArgs`, `ValidateTaskResult`), que también usan el escaneo de duplicados.
- **`contract.MarshalWire(msg)`** para serializar todo mensaje: JSON compacto sin escape HTML y sin salto final. `json.Marshal` escapa `<`, `>` y `&` dentro de `json.RawMessage` y cambiaría los bytes firmados de `args`; por eso la firma de tareas hashea `json.Compact(args)` y el envío debe conservar esos bytes.
- **Lote vs ítem en el outbox**: `OutboxPushRequest.ValidateEnvelope` valida solo el sobre (1..256 ítems, `outbox_id` estrictamente creciente). Un fallo de sobre rechaza el lote completo sin efecto (400/413, sin resultados por ítem). Con el sobre válido, `ValidateItemsWithLimits` valida cada ítem por separado: un ítem inválido es `rejected` no reintentable para ese `outbox_id` y el resto se procesa.
- **Ventana de deduplicación**: `dedupe_window_ms` se acota a `[30 días, 366 días]`. La central garantiza idempotencia por `(node_id, instance_id, outbox_id)` desde la primera recepción durante esa ventana; el nodo no reenvía un ítem con edad (`now − ready_at`) mayor que la ventana y lo descarta como rango visible.
- **Truncado de payload**: solo son válidos el sample completo, el sample sin `attrs` con `attrs_truncated: true` (sin `__truncated__`) y el marcador mínimo `{"__truncated__":true,"bytes":N}`. Las mezclas se rechazan.
- **Métodos y rutas normativos**: `contract.Operations()` devuelve la tabla cerrada `{name, method, path}` y cada ruta tiene su constante de método (`contract.MethodEnroll`, `MethodHeartbeat`, `MethodOutboxPush`, `MethodTaskPoll`, `MethodTaskResult`, `MethodKeyRotation`). Usad siempre esas constantes en cliente y servidor: el método forma parte de la cadena canónica firmada, así que un `POST` donde va `PUT` (resultado de tarea) se manifiesta como `signature_invalid`. La suite de contrato compara la tabla con `testdata/v1/operations.json` y con los constructores de ruta.

## Fixtures

`contract/testdata/v1/`:

- `signing.json`: cadenas canónicas y firmas Ed25519 deterministas para petición, alta, respuesta firmada por la central, tarea sellada y rotación de clave de nodo (doble firma).
- `messages.json`: casos válidos e inválidos para cada mensaje, con el código de error esperado. Incluye límites (ítem > 8 KiB, lote > 256) y validación de la lista blanca de `observer.config.patch`.
- `eval.json`: casos de `liveness`, `watermark`, `item_disposition`, `task_expired` y `drift`.

Los fixtures son la referencia ejecutable: si un cambio de tipo o validación no actualiza fixtures y `contracttest`, la CI lo detecta. La suite se actualiza junto con el módulo y se versiona con él.

## `scout-simnode`

Para que la central pruebe su servidor sin instalar Scout:

```sh
go run ./cmd/scout-simnode \
  -central https://central.example \
  -token <token-de-un-solo-uso> \
  -state simnode.json \
  -once
```

Sin `-once` repite el latido con el intervalo anunciado en el alta. Con capacidades habilitadas hace además poll de tareas cada `-task-poll` (1 s por defecto) y sube el resultado con `PUT` firmado: `observer.reconcile_now` devuelve `{"coalesced":false}`; `observer.config.patch` valida `if_revision`, avanza su `config_revision` (persistida en el estado) y devuelve la revisión; los resultados quedan guardados por `task_id` para responder duplicados sin reejecutar. `-once` hace alta (si hace falta), un latido, un poll sin espera y sube los resultados pendientes. Por defecto anuncia las dos capacidades del catálogo; `-capabilities ""` anuncia ninguna. Acepta `http://` solo en loopback. El estado contiene la semilla Ed25519 en claro: es una herramienta de pruebas, no la use para producción.

## Compatibilidad y versionado

- Cambios compatibles (campos opcionales nuevos, códigos de error nuevos, fixtures nuevos, tipos de tarea nuevos en el catálogo): suben el minor del módulo, no cambian `wire_version`.
- Cambios incompatibles (quitar/renombrar campos, cambiar semántica, cambiar la cadena canónica de firma, límites duros o formato del sobre): nueva `wire_version`, que convive con la anterior (N y N−1).
- El primer corte revisable fue **`v0.0.2`**. El minor **`v0.1.0`** añade los métodos HTTP normativos (`Operations()`, constantes `Method*`, fixture `operations.json`) y las tareas en `scout-simnode`, sin cambiar `wire_version` 1. La versión mínima de Scout que soporta el contrato se publica en el acuerdo. Antes de 1.0 el minor puede moverse con cambios acordados; a partir de 1.0 aplica la política de la §4 del acuerdo.
- **`v0.1.1`** corrige `eval.Watermark`: con `start=0` la frontera se cortaba en el primer intervalo y devolvía 0; ahora avanza por intervalos adyacentes (`from <= resolved+1`, sin desbordar en `MaxUint64`). Los fixtures `watermark/*` se actualizaron a la semántica documentada (contiguous 3, gap 2, discarded bridge 5, from_start 14, overlapping 5, terminal_inside_discarded 3) y se añadieron dos casos de frontera en `MaxUint64`.
