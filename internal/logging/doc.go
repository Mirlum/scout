// Package logging es el sink de logging REAL del daemon (§7, D8): log/slog
// JSON estructurado a archivo en el datadir (0600, append) + stderr opcional.
// Regla D1 (§6.2): el log NUNCA lleva contenido de transcript — los errores
// de parser solo registran offset/hash de posición (redact.ParseError). El
// canario de privacidad (§9.2) barre el archivo que este sink escribe
// (reenganche del paso 4: canario_test.go).
package logging
