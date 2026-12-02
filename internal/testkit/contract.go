package testkit

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-server/internal/apigen"
)

// RequireMatchesContract asserts that a response (status, header, body) to req conforms to
// api/openapi.yaml: status code, content type and body schema. Use it in HTTP tests so
// handlers can never drift from the contract.
func RequireMatchesContract(t testing.TB, req *http.Request, status int, header http.Header, body []byte) {
	t.Helper()
	doc, err := apigen.GetSpec()
	require.NoError(t, err)
	router, err := gorillamux.NewRouter(doc)
	require.NoError(t, err)

	r := req.Clone(context.Background())
	route, params, err := router.FindRoute(r)
	require.NoError(t, err, "request does not match any operation")

	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route},
		Status:                 status,
		Header:                 header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true},
	}
	require.NoError(t, openapi3filter.ValidateResponse(context.Background(), in), "response violates the contract: %s", body)
}
