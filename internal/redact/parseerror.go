package redact

// Parse/redaction errors (rule D1, §6.2/§9.2): a parse error records the
// offset and hash of the element — NEVER the raw line that failed. This is
// the usual path by which content leaks into logs.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// ParseError is the safe parse error (D1): identifies the position by
// element offset + hash without exposing the content.
type ParseError struct {
	Offset   int64  `json:"offset"`       // offset of the failed element (bytes in the source)
	ElemHash string `json:"element_hash"` // hash of the element (sha256 truncated, 16-byte hex): identifies it WITHOUT exposing it
	Cause    string `json:"cause"`        // SHORT parser cause (e.g. "unexpected end of JSON input")
}

// NewParseError constructs the safe parse error from the raw line/row
// that failed: it hashes raw and discards raw. The cause must be the
// parser's short error (encoding/json does not emit the input); the pattern
// redactor is also applied to the cause as a defense (e.g. a parser that
// already interpolated content formatted as sk-… does not leak the pattern).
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

// Error — the format guarantees by construction that the raw line does
// not appear: only the offset, element hash, and short cause (D1).
func (e *ParseError) Error() string {
	return fmt.Sprintf("parse error at offset %d (element %s): %s", e.Offset, e.ElemHash, e.Cause)
}
