package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// requestInfo is created by RequestID and read by logs, metrics and ErrorWriter.
type requestInfo struct {
	id    string
	route string // "GET /api/v3/parties/:partyId" (template, not the concrete path)
}

type infoKey struct{}

func info(ctx context.Context) *requestInfo {
	ri, _ := ctx.Value(infoKey{}).(*requestInfo)
	return ri
}

// RequestIDFrom returns the request id ("" outside an HTTP request).
func RequestIDFrom(ctx context.Context) string {
	if ri := info(ctx); ri != nil {
		return ri.id
	}
	return ""
}

// RouteFrom returns the matched route template, or "unmatched".
func RouteFrom(ctx context.Context) string {
	if ri := info(ctx); ri != nil && ri.route != "" {
		return ri.route
	}
	return "unmatched"
}

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

// RequestID accepts a sane client X-Request-ID or generates one, echoes it back and
// records the matched route template ("GET /api/v3/parties/:partyId") for logs and metrics.
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-ID")
		if !validRequestID.MatchString(id) {
			id = uuid.Must(uuid.NewV7()).String()
		}
		c.Header("X-Request-ID", id)
		ri := &requestInfo{id: id}
		if p := c.FullPath(); p != "" {
			ri.route = c.Request.Method + " " + p
		}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), infoKey{}, ri))
		c.Next()
	}
}

// Observer receives one call per finished request (logging, metrics).
type Observer func(r *http.Request, route string, status int, elapsed time.Duration)

// Observe calls each observer after the request finishes.
func Observe(observers ...Observer) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		for _, o := range observers {
			o(c.Request, RouteFrom(c.Request.Context()), c.Writer.Status(), time.Since(start))
		}
	}
}

// AccessLog is the Observer that writes one access log line per request.
func AccessLog(logger *slog.Logger) Observer {
	return func(r *http.Request, route string, status int, elapsed time.Duration) {
		attrs := []any{
			slog.String("request_id", RequestIDFrom(r.Context())),
			slog.String("method", r.Method),
			slog.String("route", route),
			slog.Int("status", status),
			slog.Int64("duration_ms", elapsed.Milliseconds()),
		}
		if p := principal.From(r.Context()); p.HasSession() {
			attrs = append(attrs, slog.String("account_id", p.AccountID.String()))
		}
		logger.InfoContext(r.Context(), "http request", attrs...)
	}
}

// Recover turns panics into a 500 problem and logs the stack.
func Recover(ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if v := recover(); v != nil {
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				ew.logger().ErrorContext(c.Request.Context(), "panic",
					slog.String("request_id", RequestIDFrom(c.Request.Context())),
					slog.Any("panic", v),
					slog.String("stack", string(debug.Stack())),
				)
				ew.Abort(c, apperr.ErrInternal)
			}
		}()
		c.Next()
	}
}

// SecurityHeaders sets the headers of docs/framework/07 §5.1 on every response.
// hsts adds Strict-Transport-Security (demo and production, which are served over HTTPS).
// Handlers may override Cache-Control when the API documentation declares it.
func SecurityHeaders(hsts bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-site")
		h.Set("Cache-Control", "no-store")
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		c.Next()
	}
}

// BodyLimit caps request bodies. Over-limit reads fail; BindJSON reports REQUEST_BODY_TOO_LARGE.
func BodyLimit(maxBytes int64, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength > maxBytes {
			ew.Abort(c, apperr.ErrBodyTooLarge)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		c.Next()
	}
}

// IsBodyTooLarge reports a read that hit the BodyLimit.
func IsBodyTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// CORS answers preflights for allowed origins and rejects unsafe methods whose Origin
// is present but not allowed (CSRF defence; docs/framework/07 §5). Requests without an
// Origin header (server-to-server, e.g. webhooks) pass through.
func CORS(allowed []string, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		ok := origin != "" && slices.Contains(allowed, strings.TrimRight(origin, "/"))
		h := c.Writer.Header()
		if ok {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Expose-Headers", "X-Request-ID, X-Oneshort-Session, Retry-After")
			h.Add("Vary", "Origin")
		}
		if c.Request.Method == http.MethodOptions && c.GetHeader("Access-Control-Request-Method") != "" {
			if !ok {
				ew.Abort(c, apperr.ErrOriginRejected)
				return
			}
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
			h.Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key, X-Request-ID")
			h.Set("Access-Control-Max-Age", "7200")
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		if origin != "" && !ok && !isSafeMethod(c.Request.Method) {
			ew.Abort(c, apperr.ErrOriginRejected)
			return
		}
		c.Next()
	}
}

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// SessionCookieName is the only identity carrier (docs/design/02 §3).
const SessionCookieName = "oneshort_session"

// Session resolves the session cookie into a Principal. A nil resolver (before Phase 1)
// leaves every request anonymous. Resolver errors are internal errors.
func Session(resolver principal.Resolver, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if resolver == nil {
			c.Next()
			return
		}
		token, err := c.Cookie(SessionCookieName)
		if err != nil || token == "" {
			c.Next()
			return
		}
		p, err := resolver.Resolve(c.Request.Context(), token)
		if err != nil {
			ew.Abort(c, err)
			return
		}
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), p))
		c.Next()
	}
}
