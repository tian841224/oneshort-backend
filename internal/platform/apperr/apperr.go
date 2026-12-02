// Package apperr defines the single error type that crosses layer boundaries.
//
// Rules (docs/framework/05 §5):
//   - Business errors are *Error values declared once in a module's domain/errors.go.
//   - Anything that is not an *Error is treated as an internal error: the client only
//     sees SYSTEM_INTERNAL_ERROR and the cause goes to the log.
//   - Codes are "<SCOPE>_<REASON>" and must be registered in api/openapi.yaml ErrorCode.
package apperr

import (
	"errors"
	"net/http"
)

// Kind classifies an error and decides its HTTP status.
// The zero value is KindInternal so that a forgotten Kind never leaks as a 4xx.
type Kind int

const (
	KindInternal Kind = iota
	KindInvalid
	KindUnauthenticated
	KindForbidden
	KindNotFound
	KindMethodNotAllowed
	KindConflict
	KindTooLarge
	KindRateLimited
	KindUnavailable
)

// HTTPStatus maps a Kind to its HTTP status code.
func (k Kind) HTTPStatus() int {
	switch k {
	case KindInvalid:
		return http.StatusBadRequest
	case KindUnauthenticated:
		return http.StatusUnauthorized
	case KindForbidden:
		return http.StatusForbidden
	case KindNotFound:
		return http.StatusNotFound
	case KindMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case KindConflict:
		return http.StatusConflict
	case KindTooLarge:
		return http.StatusRequestEntityTooLarge
	case KindRateLimited:
		return http.StatusTooManyRequests
	case KindUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// FieldError points at one invalid input field.
type FieldError struct {
	Field   string
	Code    string
	Message string
}

// Error is the application error. Treat values as immutable: the With* methods return copies.
type Error struct {
	Kind    Kind
	Code    string
	Message string // user-facing, Traditional Chinese; never contains internal details
	Fields  []FieldError
	Cause   error // internal cause; logged, never sent to clients
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return e.Code + ": " + e.Message + ": " + e.Cause.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Cause }

// Is matches by Code so that errors.Is works on copies created by WithCause/WithFields.
func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}
	return t.Code == e.Code
}

// WithCause returns a copy carrying an internal cause.
func (e *Error) WithCause(cause error) *Error {
	c := *e
	c.Cause = cause
	return &c
}

// WithFields returns a copy carrying field-level details.
func (e *Error) WithFields(fields ...FieldError) *Error {
	c := *e
	c.Fields = append(append([]FieldError(nil), e.Fields...), fields...)
	return &c
}

// WithMessage returns a copy with a different user-facing message (same code).
func (e *Error) WithMessage(msg string) *Error {
	c := *e
	c.Message = msg
	return &c
}

func newErr(kind Kind, code, msg string) *Error { return &Error{Kind: kind, Code: code, Message: msg} }

// Constructors. Use them only in domain/errors.go files and in platform packages.

func Invalid(code, msg string) *Error         { return newErr(KindInvalid, code, msg) }
func Unauthenticated(code, msg string) *Error { return newErr(KindUnauthenticated, code, msg) }
func Forbidden(code, msg string) *Error       { return newErr(KindForbidden, code, msg) }
func NotFound(code, msg string) *Error        { return newErr(KindNotFound, code, msg) }
func Conflict(code, msg string) *Error        { return newErr(KindConflict, code, msg) }
func TooLarge(code, msg string) *Error        { return newErr(KindTooLarge, code, msg) }
func RateLimited(code, msg string) *Error     { return newErr(KindRateLimited, code, msg) }
func Unavailable(code, msg string) *Error     { return newErr(KindUnavailable, code, msg) }

// As extracts the *Error from an error chain.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// CodeOf returns the code of an application error, or "" for any other error.
func CodeOf(err error) string {
	if e, ok := As(err); ok {
		return e.Code
	}
	return ""
}
