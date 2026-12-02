package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const spec = `
openapi: 3.0.3
info: {title: t, version: "1"}
servers: [{url: /api/v3}]
paths:
  /things:
    get:
      operationId: ListThings
      x-access: public
      parameters:
        - {name: limit, in: query, schema: {type: integer, minimum: 1, maximum: 100}}
      responses: {"200": {description: ok}}
    post:
      operationId: CreateThing
      x-access: member
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties: {name: {type: string, maxLength: 3}}
      responses: {"201": {description: ok}}
  /admin/things:
    get:
      operationId: ListThingsForAdmin
      x-access: admin
      responses: {"200": {description: ok}}
`

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newServer(t *testing.T, p principal.Principal) http.Handler {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(spec))
	require.NoError(t, err)
	ew := httpx.ErrorWriter{Logger: quiet}
	c, err := httpx.NewContract(doc, "/api/v3", ew)
	require.NoError(t, err)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, httpx.RouteFrom(r.Context()))
	})
	withPrincipal := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(principal.With(r.Context(), p)))
		})
	}
	return httpx.Chain(ok, httpx.RequestID(), httpx.Recover(ew), withPrincipal, c.Middleware())
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) httpx.Problem {
	t.Helper()
	require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var p httpx.Problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	return p
}

func TestContract_MatchesRouteAndRecordsTemplate(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer(t, principal.Principal{}).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/things?limit=5", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "GET /api/v3/things", rec.Body.String())
	require.NotEmpty(t, rec.Header().Get("X-Request-ID"))
}

func TestContract_UnknownRouteAndMethod(t *testing.T) {
	srv := newServer(t, principal.Principal{})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/nope", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, apperr.CodeRequestNotFound, decodeProblem(t, rec).Code)

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v3/things", nil))
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestContract_ValidatesQueryAndBody(t *testing.T) {
	member := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember}
	srv := newServer(t, member)

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/things?limit=0", nil))
	p := decodeProblem(t, rec)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, apperr.CodeRequestValidationFailed, p.Code)
	require.Equal(t, "limit", p.Errors[0].Field)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things", strings.NewReader(`{"name":"toolong"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	p = decodeProblem(t, rec)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "body", p.Errors[0].Field)
}

func TestContract_AccessLevels(t *testing.T) {
	cases := []struct {
		name   string
		p      principal.Principal
		method string
		path   string
		want   string
	}{
		{"anonymous on member route", principal.Principal{}, http.MethodPost, "/api/v3/things", apperr.CodeAccessSessionRequired},
		{"guest on member route", principal.Principal{Kind: principal.KindGuest}, http.MethodPost, "/api/v3/things", apperr.CodeAccessMemberRequired},
		{"member on admin route", principal.Principal{Kind: principal.KindMember}, http.MethodGet, "/api/v3/admin/things", apperr.CodeAccessAdminRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(`{"name":"ok"}`))
			req.Header.Set("Content-Type", "application/json")
			newServer(t, tc.p).ServeHTTP(rec, req)
			require.Equal(t, tc.want, decodeProblem(t, rec).Code)
		})
	}
}

func TestNewContract_RequiresXAccess(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData([]byte(strings.Replace(spec, "x-access: admin", "", 1)))
	require.NoError(t, err)

	_, err = httpx.NewContract(doc, "/api/v3", httpx.ErrorWriter{})

	require.ErrorContains(t, err, "x-access")
}

func TestCORS_RejectsUnsafeRequestsFromUnknownOrigins(t *testing.T) {
	h := httpx.Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		httpx.CORS([]string{"https://app.example"}, httpx.ErrorWriter{Logger: quiet}))

	cases := []struct {
		name, method, origin string
		want                 int
	}{
		{"allowed origin", http.MethodPost, "https://app.example", http.StatusNoContent},
		{"unknown origin unsafe", http.MethodPost, "https://evil.example", http.StatusForbidden},
		{"unknown origin safe", http.MethodGet, "https://evil.example", http.StatusNoContent},
		{"no origin (server to server)", http.MethodPost, "", http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, "/api/v3/things", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, tc.want, rec.Code)
		})
	}
}

func TestErrorWriter_HidesInternalErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil)

	httpx.ErrorWriter{Logger: quiet}.Write(rec, req, errors.New("pq: secret table details"))

	p := decodeProblem(t, rec)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, apperr.CodeSystemInternalError, p.Code)
	require.NotContains(t, rec.Body.String(), "secret")
}

func TestRecover_ReturnsProblemOnPanic(t *testing.T) {
	h := httpx.Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }),
		httpx.RequestID(), httpx.Recover(httpx.ErrorWriter{Logger: quiet}))
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))

	require.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestHealth_ReadyzReportsFailingChecks(t *testing.T) {
	h := httpx.NewHealth(httpx.Check{Name: "db", Run: func(context.Context) error { return errors.New("down") }})
	rec := httptest.NewRecorder()

	h.Readyz(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), `"db":"fail"`)
}

func TestSecurityHeaders_SetOnEveryResponse(t *testing.T) {
	for _, hsts := range []bool{false, true} {
		h := httpx.Chain(http.NotFoundHandler(), httpx.SecurityHeaders(hsts))
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/anything", nil))

		require.Equal(t, "default-src 'none'; frame-ancestors 'none'", rec.Header().Get("Content-Security-Policy"))
		require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
		require.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
		require.Equal(t, "same-site", rec.Header().Get("Cross-Origin-Resource-Policy"))
		if hsts {
			require.Equal(t, "max-age=31536000", rec.Header().Get("Strict-Transport-Security"))
		} else {
			require.Empty(t, rec.Header().Get("Strict-Transport-Security"))
		}
	}
}
