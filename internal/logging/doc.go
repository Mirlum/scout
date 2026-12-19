// Package logging is the daemon's REAL logging sink (§7, D8): structured
// log/slog JSON to a file in the datadir (0600, append) + optional stderr.
// Rule D1 (§6.2): the log NEVER contains transcript content — parser errors
// record only a positional offset/hash (redact.ParseError). The privacy
// canary (§9.2) scans the file written by this sink (step 4 reconnection:
// canario_test.go).
package logging
