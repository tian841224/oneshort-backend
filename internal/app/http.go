package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tian841224/oneshort-server/internal/apigen"
	cataloghttp "github.com/tian841224/oneshort-server/internal/catalog/httpapi"
	"github.com/tian841224/oneshort-server/internal/platform/httpx"
)

// APIPrefix is the base path of every HTTP API operation.
const APIPrefix = "/api/v3"

// MaxBodyBytes is the default request body limit (security constant, docs/framework/07 §3).
const MaxBodyBytes = 1 << 20

// apiServer embeds every module's handler. It must implement the whole generated
// interface, so a missing operation is a compile error.
type apiServer struct {
	*cataloghttp.Handler
}

var _ apigen.StrictServerInterface = apiServer{}

// HTTPHandler assembles the middleware chain, the generated router and the infra routes.
func (c *Container) HTTPHandler() (http.Handler, *httpx.Health, error) {
	ew := httpx.ErrorWriter{Logger: c.Logger}

	doc, err := apigen.GetSpec()
	if err != nil {
		return nil, nil, fmt.Errorf("app: load embedded spec: %w", err)
	}
	contract, err := httpx.NewContract(doc, APIPrefix, ew)
	if err != nil {
		return nil, nil, err
	}

	server := apiServer{Handler: c.Catalog.HTTP()}
	strict := apigen.NewStrictHandlerWithOptions(server, nil, apigen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  ew.RequestError,
		ResponseErrorHandlerFunc: ew.Write,
	})

	mux := http.NewServeMux()
	apigen.HandlerWithOptions(strict, apigen.StdHTTPServerOptions{
		BaseURL:          APIPrefix,
		BaseRouter:       mux,
		ErrorHandlerFunc: ew.RequestError,
	})

	health := httpx.NewHealth(
		httpx.Check{Name: "database", Run: func(ctx context.Context) error { return c.Pool.Ping(ctx) }},
		httpx.Check{Name: "migrations", Run: c.Migrator.CheckUpToDate},
	)
	mux.HandleFunc("GET /livez", health.Livez)
	mux.HandleFunc("GET /readyz", health.Readyz)
	mux.Handle("GET /metrics", c.Metrics.Handler(c.Config.MetricsBearerToken))

	handler := httpx.Chain(mux,
		httpx.RequestID(),
		httpx.Observe(quietInfra(httpx.AccessLog(c.Logger)), c.Metrics.ObserveHTTP),
		httpx.Recover(ew),
		httpx.SecurityHeaders(),
		httpx.BodyLimit(MaxBodyBytes),
		httpx.CORS(c.Config.HTTPAllowedOrigins, ew),
		httpx.Session(c.Resolver, ew),
		contract.Middleware(),
	)
	return handler, health, nil
}

// quietInfra skips access logs for probes and metrics scrapes.
func quietInfra(next httpx.Observer) httpx.Observer {
	return func(r *http.Request, route string, status int, elapsed time.Duration) {
		if r.URL.Path == "/livez" || r.URL.Path == "/readyz" || strings.HasPrefix(r.URL.Path, "/metrics") {
			return
		}
		next(r, route, status, elapsed)
	}
}
