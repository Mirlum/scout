package store

// El driver SQLite del buffer es puro-Go (modernc.org/sqlite, D1/ADR-0001) para
// mantener CGO_ENABLED=0 y cross-compile trivial de la matriz de 5 targets
// (§8.3). El driver se registra en side-effect con el blank import.
import _ "modernc.org/sqlite"

// TODO(M1.1, §12 paso 1): DDL consolidado §5 (v1.2) — meta, agents, samples,
// samples_rollup (C5), cursors (fuente sin rutas en claro, C4), commands
// (reservada y vacía), sync_outbox, schema_observations; PRAGMAs del buffer
// propio (auto_vacuum=incremental, checkpoint 60 s SOLO sobre buffer propio,
// nunca sobre BDs de harnesses, §3.1); retención (crudo 7 días, rollup 365,
// tope 200 MB) §5.
// TODO(M1.4, §12 paso 4): escritura única del daemon; CLI abre mode=ro con
// busy_timeout 2000 ms (D5, R4); NUNCA bloquear el SQLite con el lock del
// daemon (C2: el lock es a nivel de SO sobre daemon.lock).
