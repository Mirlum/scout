# r13-robustez — robustez del parser JSONL (R13) + canario D1 (§9.2)

Un solo transcript con TODAS las adversidades documentadas (R13, H6):

1. **BOM inicial + CRLF** (R13b): el archivo arranca con `EF BB BF` y usa
   `\r\n` — los offsets del cursor son SIEMPRE bytes reales y no se rompen.
2. **Línea gigante** (~600 KB con contenido ficticio dentro — R13a): el
   parser lee por STREAMING desde el cursor; JAMÁS carga el archivo entero.
3. **Línea malformada CON SECRETOS FALSOS** (canario D1, §9.2): la línea
   contiene `sk-fake-CANARY_Kj8mQ2xZ` y `p4ssCANARIO-7k2mQ` (ver
   `planted.json`); el parseo falla y el error registra offset + hash del
   elemento, JAMÁS la línea cruda. El test barre la salida del parser, el
   buffer (bytes crudos + volcado) y el "log": NINGÚN marcador puede
   aparecer.
4. **Tipo desconocido** (`future-entry-9x`): NO está en `known_discarded` →
   `unknown_lines` = 1 (insumo de schema_drift, H5/§9.5).
5. **Non-transcripts en el dir del slug** (H6d): `notes.txt` y
   `debug-log.jsonl` (nombre NO uuid) → tolerados sin alarmar.
6. **ÚLTIMA línea truncada** (R13d, append concurrente): JSON a medias SIN
   terminador → se descarta silenciosamente y el cursor queda al INICIO de
   esa línea para re-parsearla en la próxima pasada.

Los marcadores sembrados (content de prompts, toolUseResult.stdout, gitBranch,
cwd) JAMÁS se extraen: `content` no está en allow y `cwd` se hashea con la
clave local (H4).

Schema documental NO observado en disco: `schema_unverified` hasta captura
real (§9.3, nota honesta).
