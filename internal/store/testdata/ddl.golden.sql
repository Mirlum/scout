=== agent_locations
CREATE TABLE agent_locations ( agent_id TEXT PRIMARY KEY, -- '<harness>:<native-id>' (identity contract v1, I1; logical FK to agents — no REFERENCES: agents is pruned first). PK = agent_id: the upsert does NOT create different rows for path variation (the path stopped being in the key, I5) working_directory TEXT, -- cleartext project path (LOCAL-ONLY); NULL = unknown (not rebuilt from the slug, R5) host TEXT NOT NULL, -- host_id from meta (§5, future sync); does not travel display_name TEXT NOT NULL, -- readable name: '<project-folder> <short-session-id>' (e.g. 'my-project b3f5F'); the session title is NOT used (content derived from the prompt, v1.6) updated_at INTEGER NOT NULL -- epoch ms )
=== agents
CREATE TABLE agents ( agent_id TEXT PRIMARY KEY, -- '<harness>:<native-id>' (identity contract v1, v1.7/I1: ONLY harness + native session id; NEVER path, version or project hash. The PK IS the UNIQUE constraint of the composition: the same native session → ONE row, I2) harness TEXT NOT NULL, version TEXT, -- harness version inferred (if it could be determined) project_hash TEXT, -- local hash of the project slug/path (§6.2; NEVER the cleartext path; CORRELATION data, not identity — I1) parent_agent_id TEXT, -- D6/X2 (v1.5): root→subagent relation; NULL = root session; the "agents" count in status counts ROOT SESSIONS (presentation, X2) first_seen INTEGER NOT NULL, -- epoch ms last_seen INTEGER NOT NULL -- epoch ms )
=== commands
CREATE TABLE commands ( id TEXT PRIMARY KEY, agent_id TEXT NOT NULL, action TEXT NOT NULL, -- 'pause' | 'switch_model' | 'deploy' | ... estado TEXT NOT NULL, -- 'pending' | 'accepted' | 'rejected' | 'done' | 'failed' ts INTEGER NOT NULL )
=== cursors
CREATE TABLE cursors ( fuente TEXT PRIMARY KEY, -- path RELATIVE to the watched root with a hashed slug (e.g. '<H1>/<uuid>.jsonl') or table identifier: NEVER a cleartext absolute path (C4). v1.7/I5: the entry is NORMALIZED before hashing (separators/case/Windows 8.3) cursor TEXT NOT NULL, -- file offset | rowid/orderBy inode TEXT, -- OS inode/file-id (survives transcript renames) updated_at INTEGER NOT NULL )
=== idx_agents_harness
CREATE INDEX idx_agents_harness ON agents(harness, last_seen DESC)
=== idx_samples_agent_ts
CREATE INDEX idx_samples_agent_ts ON samples(agent_id, ts DESC)
=== idx_samples_estado
CREATE INDEX idx_samples_estado ON samples(estado, ts DESC)
=== meta
CREATE TABLE meta ( key TEXT PRIMARY KEY, -- 'schema_version', 'identity_version' (v1.7/I1), 'identity_migrated' (v1.7/I4), 'host_id', 'hash_key_id', 'daemon_lock_file', 'daemon_pid', -- 'install_uid' (stable uuid for §11), 'last_reconcile' value TEXT NOT NULL )
=== samples
CREATE TABLE samples ( id INTEGER PRIMARY KEY AUTOINCREMENT, -- = sync_seq (locally monotonic, fleet_events.seq pattern) agent_id TEXT NOT NULL REFERENCES agents(agent_id), ts INTEGER NOT NULL, -- epoch ms model TEXT, -- model name (allowlist) tokens INTEGER, -- tokens for the sample period (in+out; breakdown in attrs if present) estado TEXT NOT NULL, -- 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN' (§1.5) confidence TEXT NOT NULL, -- 'measured' | 'estimated' (§1.5) attrs TEXT -- METRICS-ONLY JSON (allowlist; ≤ 8 KB; includes status_reason, cost_usd when the source provides it, tool call count). No content. )
=== samples_rollup
CREATE TABLE samples_rollup ( bucket_start INTEGER NOT NULL, -- epoch ms aligned to 1 hour agent_id TEXT NOT NULL REFERENCES agents(agent_id), tokens_in INTEGER NOT NULL DEFAULT 0, -- breakdown when the source provides it (attrs); otherwise total in tokens_in tokens_out INTEGER NOT NULL DEFAULT 0, cost_usd REAL, -- when available in the source max_estado TEXT NOT NULL, -- max severity in the bucket (OK < WARNING < CRITICAL; UNKNOWN counted separately) samples INTEGER NOT NULL, -- number of samples in the bucket PRIMARY KEY (bucket_start, agent_id) )
=== schema_observations
CREATE TABLE schema_observations ( harness TEXT NOT NULL, strategy TEXT NOT NULL, schema_hash TEXT NOT NULL, -- stable hash of the observed shape (entry keys/columns) first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, sample_ok INTEGER NOT NULL, sample_unknown INTEGER NOT NULL, PRIMARY KEY (harness, strategy, schema_hash) )
=== sync_outbox
CREATE TABLE sync_outbox ( sync_seq INTEGER PRIMARY KEY, -- samples.id or other pushable events kind TEXT NOT NULL, -- 'sample' | 'state_change' | 'drift' | 'warning' | 'critical' payload TEXT NOT NULL, -- JSON already redacted and TRUNCATED TO 8 KB (S6a limit) ready_at INTEGER NOT NULL, sent_at INTEGER -- NULL = pending (for the future push) )
