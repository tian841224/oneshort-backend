// Package httpx is the HTTP infrastructure: middleware chain, contract enforcement,
// problem+json errors and health endpoints. It contains no business logic.
package httpx

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// Problem is the RFC 9457 body. Keep it in sync with components/schemas/Problem in api/openapi.yaml.
type Problem struct {
	Type      string         `json:"type"`
	Title     string         `json:"title"`
	Status    int            `json:"status"`
	Code      string         `json:"code"`
	Detail    string         `json:"detail"`
	Errors    []ProblemField `json:"errors,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
}

// ProblemField is one entry of Problem.Errors.
type ProblemField struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// ErrorWriter renders errors as problem+json and logs internal errors.
type ErrorWriter struct {
	Logger *slog.Logger
}

// Write renders err. Non-*apperr.Error values become SYSTEM_INTERNAL_ERROR; their details
// are logged (with the request id) and never sent to the client.
func (ew ErrorWriter) Write(w http.ResponseWriter, r *http.Request, err error) {
	ae, ok := apperr.As(err)
	if !ok || ae.Kind == apperr.KindInternal {
		ew.logger().ErrorContext(r.Context(), "request failed",
			slog.String("request_id", RequestIDFrom(r.Context())),
			slog.String("method", r.Method),
			slog.String("route", RouteFrom(r.Context())),
			slog.Any("error", err),
		)
		ae = apperr.ErrInternal
	} else if ae.Cause != nil && ae.Kind == apperr.KindUnavailable {
		ew.logger().WarnContext(r.Context(), "dependency unavailable",
			slog.String("request_id", RequestIDFrom(r.Context())),
			slog.Any("error", err),
		)
	}
	status := ae.Kind.HTTPStatus()
	p := Problem{
		Type:      "about:blank",
		Title:     http.StatusText(status),
		Status:    status,
		Code:      ae.Code,
		Detail:    ae.Message,
		RequestID: RequestIDFrom(r.Context()),
	}
	for _, f := range ae.Fields {
		p.Errors = append(p.Errors, ProblemField(f))
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func (ew ErrorWriter) logger() *slog.Logger {
	if ew.Logger != nil {
		return ew.Logger
	}
	return slog.Default()
}

// RequestError adapts strict-server request decoding errors (malformed JSON etc.).
func (ew ErrorWriter) RequestError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		ew.Write(w, r, ae)
		return
	}
	ew.Write(w, r, apperr.ErrValidation.WithCause(err).WithFields(apperr.FieldError{
		Field: "body", Code: apperr.CodeRequestValidationFailed, Message: err.Error(),
	}))
}
