package contract

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ErrorCode is a stable, machine-readable error code. Clients must decide
// retry behaviour from the boolean Retryable flag, never from the code, so
// new codes can be added within the same wire version.
type ErrorCode string

// Error codes of wire version 1.
const (
	CodeEnrollTokenInvalid     ErrorCode = "enroll_token_invalid"
	CodeEnrollTokenExpired     ErrorCode = "enroll_token_expired"
	CodeEnrollTokenUsed        ErrorCode = "enroll_token_used"
	CodeSignatureInvalid       ErrorCode = "signature_invalid"
	CodeTimestampOutOfWindow   ErrorCode = "timestamp_out_of_window"
	CodeNonceReused            ErrorCode = "nonce_reused"
	CodeKeyUnknown             ErrorCode = "key_unknown"
	CodeKeyRevoked             ErrorCode = "key_revoked"
	CodeNodeRevoked            ErrorCode = "node_revoked"
	CodeWireVersionUnsupported ErrorCode = "wire_version_unsupported"
	CodeInstanceSuperseded     ErrorCode = "instance_superseded"
	CodeBatchTooLarge          ErrorCode = "batch_too_large"
	CodeItemTooLarge           ErrorCode = "item_too_large"
	CodePayloadTooLarge        ErrorCode = "payload_too_large"
	CodeBadRequest             ErrorCode = "bad_request"
	CodeUnknownKind            ErrorCode = "unknown_kind"
	CodeMalformedItem          ErrorCode = "malformed_item"
	CodeTaskExpired            ErrorCode = "task_expired"
	CodeTaskUnknownType        ErrorCode = "task_unknown_type"
	CodeTaskUnsupportedVersion ErrorCode = "task_unsupported_version"
	CodeTaskArgsInvalid        ErrorCode = "task_args_invalid"
	CodeTaskCapabilityMissing  ErrorCode = "task_capability_missing"
	CodeRevisionConflict       ErrorCode = "revision_conflict"
	CodeConfigReadFailed       ErrorCode = "config_read_failed"
	CodeConfigWriteFailed      ErrorCode = "config_write_failed"
	CodeDaemonUnavailable      ErrorCode = "daemon_unavailable"
	CodeRateLimited            ErrorCode = "rate_limited"
	CodeInternalError          ErrorCode = "internal_error"
	CodeUnavailable            ErrorCode = "unavailable"
)

var errorCodeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ValidErrorCode reports whether s is a syntactically valid error code.
// Receivers never switch on the code for control flow, so new codes within
// the same wire version are compatible.
func ValidErrorCode(s string) bool { return errorCodeRe.MatchString(s) }

// DefaultRetryable reports the default retryability of a known code. Servers
// still send the flag explicitly on every error; this helper only avoids
// accidental disagreement for the codes that are inherently transient.
func DefaultRetryable(code ErrorCode) bool {
	switch code {
	case CodeRateLimited, CodeInternalError, CodeUnavailable:
		return true
	default:
		return false
	}
}

// ErrorBody is the error object carried by HTTP-level error responses.
type ErrorBody struct {
	Code         ErrorCode `json:"code"`
	Message      string    `json:"message,omitempty"`
	Retryable    bool      `json:"retryable"`
	RetryAfterMS *int64    `json:"retry_after_ms,omitempty"`
}

// ErrorResponse is the JSON body of an HTTP-level error response.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// Validate checks an ErrorResponse.
func (e ErrorResponse) Validate() error {
	if strings.TrimSpace(string(e.Error.Code)) == "" {
		return invalid(CodeBadRequest, "error.code", "error code is required")
	}
	if err := validateMessage("error.message", e.Error.Message); err != nil {
		return err
	}
	if e.Error.RetryAfterMS != nil {
		v := *e.Error.RetryAfterMS
		if v < 0 || v > MaxRetryAfterMS {
			return invalid(CodeBadRequest, "error.retry_after_ms", "retry_after_ms out of range [0,%d]", MaxRetryAfterMS)
		}
	}
	return nil
}

// ValidationError is a contract validation failure carrying a stable code.
type ValidationError struct {
	Code  ErrorCode
	Field string
	Msg   string
}

func (e *ValidationError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Msg, e.Field)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Msg)
}

// ErrorCodeOf returns the contract code of err, or "" if err is not a
// contract validation error.
func ErrorCodeOf(err error) ErrorCode {
	var ve *ValidationError
	if errors.As(err, &ve) {
		return ve.Code
	}
	return ""
}

func invalid(code ErrorCode, field, format string, args ...any) error {
	return &ValidationError{Code: code, Field: field, Msg: fmt.Sprintf(format, args...)}
}

// validateMessage bounds and sanity-checks a short, untrusted message.
func validateMessage(field, msg string) error {
	if len(msg) > MaxMessageBytes {
		return invalid(CodeBadRequest, field, "message exceeds %d bytes", MaxMessageBytes)
	}
	if !utf8.ValidString(msg) {
		return invalid(CodeBadRequest, field, "message is not valid UTF-8")
	}
	if strings.ContainsAny(msg, "\x00\r\n") {
		return invalid(CodeBadRequest, field, "message must be a single line")
	}
	return nil
}
