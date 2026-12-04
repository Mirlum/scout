package redact

// Errores de parseo/redacción (regla D1, §6.2/§9.2): un error de parseo
// registra offset y hash del elemento — JAMÁS la línea cruda que falló. La
// vía habitual de fuga de contenido a logs es precisamente esta.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// ParseError es el error seguro de parseo (D1): identifica la posición por
// offset + hash del elemento sin exponer el contenido.
type ParseError struct {
	Offset   int64  `json:"offset"`        // offset del elemento que falló (bytes en la fuente)
	ElemHash string `json:"element_hash"`  // hash (sha256 truncado, hex 16) del elemento: identifica SIN exponer
	Cause    string `json:"cause"`         // causa CORTA del parser (p. ej. "unexpected end of JSON input")
}

// NewParseError construye el error de parseo seguro desde la línea/fila cruda
// que falló: toma el hash de raw y descarta raw. La causa debe ser el error
// corto del parser (encoding/json no emite la entrada); se aplica además el
// redactor de patrones a la causa como defensa (p. ej. un parser que ya
// interpoló contenido con formato sk-… no fuga el patrón).
func NewParseError(offset int64, raw []byte, cause error) *ParseError {
	sum := sha256.Sum256(raw)
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	return &ParseError{
		Offset:   offset,
		ElemHash: hex.EncodeToString(sum[:16]),
		Cause:    PatternRedact(msg),
	}
}

// Error — el formato garantiza por construcción que la línea cruda no
// aparece: solo offset, hash de elemento y causa corta (D1).
func (e *ParseError) Error() string {
	return fmt.Sprintf("parse error en offset %d (elemento %s): %s", e.Offset, e.ElemHash, e.Cause)
}
