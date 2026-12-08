=== agent_locations
CREATE TABLE agent_locations ( agent_id TEXT PRIMARY KEY, -- '<harness>:<id-nativo>' (contrato de identidad v1, I1; FK lógica a agents — sin REFERENCES: agents se poda antes). PK = agent_id: el upsert NO crea filas distintas por variación de la ruta (la ruta dejó de estar en la clave, I5) working_directory TEXT, -- ruta del proyecto en claro (LOCAL-ONLY); NULL = desconocida (no se reconstruye desde el slug, R5) host TEXT NOT NULL, -- host_id de meta (§5, sync futuro); no viaja display_name TEXT NOT NULL, -- nombre legible: '<carpeta-del-proyecto> <id-corto-de-sesión>' (p. ej. 'mi-proyecto b3f5F'); el título de la sesión NO se usa (contenido derivado del prompt, v1.6) updated_at INTEGER NOT NULL -- epoch ms )
=== agents
CREATE TABLE agents ( agent_id TEXT PRIMARY KEY, -- '<harness>:<id-nativo>' (contrato de identidad v1, v1.7/I1: SOLO harness + id nativo de sesión; NUNCA ruta, versión ni hash de proyecto. La PK ES la restricción UNIQUE de la composición: la misma sesión nativa → UNA fila, I2) harness TEXT NOT NULL, version TEXT, -- versión del harness inferida (si se pudo determinar) project_hash TEXT, -- hash local del slug/ruta de proyecto (§6.2; NUNCA la ruta en claro; DATO de correlación, no identidad — I1) parent_agent_id TEXT, -- D6/X2 (v1.5): relación raíz→subagente; NULL = sesión raíz; el conteo de "agentes" en status es de SESIONES RAÍZ (presentación, X2) first_seen INTEGER NOT NULL, -- epoch ms last_seen INTEGER NOT NULL -- epoch ms )
=== commands
CREATE TABLE commands ( id TEXT PRIMARY KEY, agent_id TEXT NOT NULL, action TEXT NOT NULL, -- 'pause' | 'switch_model' | 'deploy' | ... estado TEXT NOT NULL, -- 'pending' | 'accepted' | 'rejected' | 'done' | 'failed' ts INTEGER NOT NULL )
=== cursors
CREATE TABLE cursors ( fuente TEXT PRIMARY KEY, -- ruta RELATIVA al root vigilado con slug hasheado (p. ej. '<H1>/<uuid>.jsonl') o identificador de tabla: NUNCA ruta absoluta en claro (C4). v1.7/I5: la entrada se NORMALIZA antes de hashear (separadores/mayúsculas/8.3 de Windows) cursor TEXT NOT NULL, -- offset de archivo | rowid/orderBy inode TEXT, -- inodo/file-id del OS (sobrevive a renombres de transcript) updated_at INTEGER NOT NULL )
=== idx_agents_harness
CREATE INDEX idx_agents_harness ON agents(harness, last_seen DESC)
=== idx_samples_agent_ts
CREATE INDEX idx_samples_agent_ts ON samples(agent_id, ts DESC)
=== idx_samples_estado
CREATE INDEX idx_samples_estado ON samples(estado, ts DESC)
=== meta
CREATE TABLE meta ( key TEXT PRIMARY KEY, -- 'schema_version', 'identity_version' (v1.7/I1), 'identity_migrated' (v1.7/I4), 'host_id', 'hash_key_id', 'daemon_lock_file', 'daemon_pid', -- 'install_uid' (uuid estable p/ §11), 'last_reconcile' value TEXT NOT NULL )
=== samples
CREATE TABLE samples ( id INTEGER PRIMARY KEY AUTOINCREMENT, -- = sync_seq (monótono local, patrón fleet_events.seq) agent_id TEXT NOT NULL REFERENCES agents(agent_id), ts INTEGER NOT NULL, -- epoch ms model TEXT, -- nombre del modelo (allowlist) tokens INTEGER, -- tokens del periodo de la muestra (in+out; desglose en attrs si existe) estado TEXT NOT NULL, -- 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN' (§1.5) confidence TEXT NOT NULL, -- 'measured' | 'estimated' (§1.5) attrs TEXT -- JSON SOLO-MÉTRICAS (allowlist; ≤ 8 KB; incluye status_reason, cost_usd si la fuente lo da, conteo de tool calls). Nada de contenido. )
=== samples_rollup
CREATE TABLE samples_rollup ( bucket_start INTEGER NOT NULL, -- epoch ms alineado a 1 hora agent_id TEXT NOT NULL REFERENCES agents(agent_id), tokens_in INTEGER NOT NULL DEFAULT 0, -- desglose si la fuente lo provee (attrs); si no, total en tokens_in tokens_out INTEGER NOT NULL DEFAULT 0, cost_usd REAL, -- si disponible en la fuente max_estado TEXT NOT NULL, -- máxima severidad del bucket (OK < WARNING < CRITICAL; UNKNOWN se cuenta aparte) samples INTEGER NOT NULL, -- nº de muestras del bucket PRIMARY KEY (bucket_start, agent_id) )
=== schema_observations
CREATE TABLE schema_observations ( harness TEXT NOT NULL, strategy TEXT NOT NULL, schema_hash TEXT NOT NULL, -- hash estable del shape observado (claves de entries/columnas) first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, sample_ok INTEGER NOT NULL, sample_unknown INTEGER NOT NULL, PRIMARY KEY (harness, strategy, schema_hash) )
=== sync_outbox
CREATE TABLE sync_outbox ( sync_seq INTEGER PRIMARY KEY, -- samples.id u otros eventos push-ables kind TEXT NOT NULL, -- 'sample' | 'state_change' | 'drift' | 'warning' | 'critical' payload TEXT NOT NULL, -- JSON ya redactado y TRUNCADO A 8 KB (límite S6a) ready_at INTEGER NOT NULL, sent_at INTEGER -- NULL = pendiente (para el push futuro) )
