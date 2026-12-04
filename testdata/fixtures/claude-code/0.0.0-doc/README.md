# Fixtures documentales: 0.0.0-doc (§12 paso 7, M1.5)

Versión placeholder-documental: el host NO tiene claude-code (ORD v1.3), así
que la "versión" es sintética (`0.0.0-doc`). Cuando se capture una
instalación real, los fixtures de la versión real (p. ej. `2.1.9/`)
reemplazan/complementan estos casos y el hash del shape real se registra en
`schema_observations` → el harness deja de reportar `schema_unverified`.

**Procedencia:** shapes del análisis documental del diseño (§2.1, H1–H6 v1.3)
y de fuentes verificadas públicas del formato JSONL (RESEARCH-HARNESSES.md);
contenido 100 % sintético; secretos falsos sembrados para el canario (§9.2).

**Regenerar los .jsonl:** `go run testdata/fixtures/claude-code/0.0.0-doc/gen/gen.go`
(no toca READMEs ni `manifest-expected.json`; el golden lo regenera el test
con `AGENTWATCH_GOLDEN_UPDATE=1`).
