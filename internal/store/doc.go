// Package store implementa el buffer SQLite local <datadir>/buffer.db en WAL
// (§5): esquema consolidado de 6 tablas de contrato + 1 auxiliar, un solo
// escritor, retención y compactación (rollup horario antes de podar crudo,
// C5), outbox de sync futuro y observations de schema para drift (A1).
package store
