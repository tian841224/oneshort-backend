package testkit

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// APIDoc loads api/openapi.yaml, the hand-maintained HTTP API documentation.
func APIDoc(t testing.TB) *openapi3.T { return loadDoc(t, "openapi.yaml") }

// EventsDoc loads api/events.yaml, the hand-maintained realtime event documentation.
func EventsDoc(t testing.TB) *openapi3.T { return loadDoc(t, "events.yaml") }

func loadDoc(t testing.TB, name string) *openapi3.T {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	path := filepath.Join(filepath.Dir(file), "..", "..", "api", name)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	require.NoError(t, doc.Validate(context.Background()), "api/%s is not valid OpenAPI", name)
	return doc
}

// RequireMatchesContract asserts that a response (status, header, body) to req conforms to
// api/openapi.yaml: status code, content type and body schema. Use it in HTTP tests so
// handlers can never drift from the documentation.
func RequireMatchesContract(t testing.TB, req *http.Request, status int, header http.Header, body []byte) {
	t.Helper()
	RequireMatchesSpec(t, APIDoc(t), req, status, header, body)
}

// RequireMatchesSpec is RequireMatchesContract against an explicit document (tests of
// testkit itself, before the contract has operations of its own).
func RequireMatchesSpec(t testing.TB, doc *openapi3.T, req *http.Request, status int, header http.Header, body []byte) {
	t.Helper()
	require.NoError(t, MatchSpec(doc, req, status, header, body))
}

// MatchSpec validates the response and returns the violation instead of failing.
func MatchSpec(doc *openapi3.T, req *http.Request, status int, header http.Header, body []byte) error {
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return err
	}
	r := req.Clone(context.Background())
	route, params, err := router.FindRoute(r)
	if err != nil {
		return err
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route},
		Status:                 status,
		Header:                 header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true},
	}
	return openapi3filter.ValidateResponse(context.Background(), in)
}

// RequireRoutesMatchDoc asserts that the mounted routes and api/openapi.yaml list the same
// operations with the same access level. Operations marked x-status: unreleased must be
// documented but not mounted. Gin path parameters (:id, *id) match OpenAPI ones ({id}).
func RequireRoutesMatchDoc(t testing.TB, doc *openapi3.T, routes []httpx.Route) {
	t.Helper()
	require.Empty(t, RoutesDiff(doc, routes))
}

// RoutesDiff returns every mismatch between routes and doc (empty when they agree).
func RoutesDiff(doc *openapi3.T, routes []httpx.Route) []string {
	documented := map[string]httpx.Access{}
	unreleased := map[string]bool{}
	var diff []string
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			key := method + " " + path
			access, _ := op.Extensions["x-access"].(string)
			if access == "" {
				diff = append(diff, key+": api/openapi.yaml has no x-access")
			}
			if status, _ := op.Extensions["x-status"].(string); status == "unreleased" {
				unreleased[key] = true
				continue
			}
			documented[key] = httpx.Access(access)
		}
	}
	mounted := map[string]bool{}
	for _, r := range routes {
		key := r.Method + " " + openAPIPath(r.Path)
		mounted[key] = true
		switch want, ok := documented[key]; {
		case unreleased[key]:
			diff = append(diff, key+": marked x-status: unreleased but mounted")
		case !ok:
			diff = append(diff, key+": mounted but missing from api/openapi.yaml")
		case want != r.Access:
			diff = append(diff, fmt.Sprintf("%s: access %q in code, x-access %q in api/openapi.yaml", key, r.Access, want))
		}
	}
	for key := range documented {
		if !mounted[key] {
			diff = append(diff, key+": documented in api/openapi.yaml but not mounted")
		}
	}
	sort.Strings(diff)
	return diff
}

func openAPIPath(ginPath string) string {
	parts := strings.Split(ginPath, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ":") || strings.HasPrefix(p, "*") {
			parts[i] = "{" + p[1:] + "}"
		}
	}
	return strings.Join(parts, "/")
}
