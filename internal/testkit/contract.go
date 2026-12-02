package testkit

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/apigen"
)

// RequireMatchesContract asserts that a response (status, header, body) to req conforms to
// api/openapi.yaml: status code, content type and body schema. Use it in HTTP tests so
// handlers can never drift from the contract.
func RequireMatchesContract(t testing.TB, req *http.Request, status int, header http.Header, body []byte) {
	t.Helper()
	doc, err := apigen.GetSpec()
	require.NoError(t, err)
	RequireMatchesSpec(t, doc, req, status, header, body)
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
