package app

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// APIPrefix is the base path of every HTTP API operation.
const APIPrefix = "/api/v3"

// MaxBodyBytes is the default request body limit (security constant, docs/framework/07 §3).
const MaxBodyBytes = 1 << 20

// APIRoutes lists every mounted API operation. Each module's httpapi.Routes() is appended
// here (from 0.4 on). Operations marked x-status: unreleased in api/openapi.yaml are not
// listed. Tests check this list against api/openapi.yaml (path, method, x-access).
func (c *Container) APIRoutes() []httpx.Route {
	return nil
}

// HTTPHandler assembles the Gin engine: middlewares, API routes and infra routes.
func (c *Container) HTTPHandler() (http.Handler, *httpx.Health, error) {
	ew := httpx.ErrorWriter{Logger: c.Logger}
	engine := httpx.NewEngine(ew)
	engine.Use(
		httpx.RequestID(),
		httpx.Observe(quietInfra(httpx.AccessLog(c.Logger)), c.Metrics.ObserveHTTP),
		httpx.Recover(ew),
		httpx.SecurityHeaders(c.Config.AppEnv.UsesHTTPS()),
		httpx.BodyLimit(MaxBodyBytes, ew),
		httpx.CORS(c.Config.Environment.HTTP.AllowedOrigins, ew),
		httpx.Session(c.Resolver, ew),
	)

	if err := httpx.Mount(engine.Group(APIPrefix), ew, c.APIRoutes()); err != nil {
		return nil, nil, err
	}

	health := httpx.NewHealth(
		httpx.Check{Name: "database", Run: func(ctx context.Context) error { return c.Pool.Ping(ctx) }},
		httpx.Check{Name: "migrations", Run: c.Migrator.CheckUpToDate},
	)
	engine.GET("/livez", health.Livez)
	engine.GET("/readyz", health.Readyz)
	engine.GET("/metrics", gin.WrapH(c.Metrics.Handler(c.Config.MetricsBearerToken)))
	return engine, health, nil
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
