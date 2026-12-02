// Package observability sets up logging and metrics (docs/framework/09 §2–§3,
// docs/framework/11 §2). Tracing (OpenTelemetry) is added in Phase 7.
package observability

import (
	"context"
	"crypto/subtle"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// ServiceName is the `service` label of every signal this process emits.
const ServiceName = "backend"

// NewLogger returns a JSON slog logger tagged with env and service, and installs it as
// the default. Use slog only; fmt.Print* and the log package are forbidden by lint.
func NewLogger(w io.Writer, env string, level slog.Level) *slog.Logger {
	l := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})).
		With(slog.String("env", env), slog.String("service", ServiceName))
	slog.SetDefault(l)
	return l
}

// Metrics owns the Prometheus registry and the shared collectors. Every series carries
// the env and service labels (docs/framework/11 §2).
type Metrics struct {
	gatherer   prometheus.Gatherer
	registerer prometheus.Registerer

	httpRequests      *prometheus.CounterVec
	httpDuration      *prometheus.HistogramVec
	txRetries         *prometheus.CounterVec
	jobRuns           *prometheus.CounterVec
	jobDuration       *prometheus.HistogramVec
	schedulerLeader   prometheus.Gauge
	postgresAvailable prometheus.Gauge
}

// NewMetrics registers the process, Go and application collectors.
func NewMetrics(env string) *Metrics {
	reg := prometheus.NewRegistry()
	wrapped := prometheus.WrapRegistererWith(prometheus.Labels{"env": env, "service": ServiceName}, reg)
	m := &Metrics{
		gatherer:   reg,
		registerer: wrapped,
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total", Help: "HTTP requests by route template, method and status.",
		}, []string{"route", "method", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "http_request_duration_seconds", Help: "HTTP request latency by route template and method.",
			Buckets: prometheus.DefBuckets,
		}, []string{"route", "method"}),
		txRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tx_retries_total", Help: "Transactions retried after a serialization failure or deadlock.",
		}, []string{"reason"}),
		jobRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "job_runs_total", Help: "Scheduled job executions by job and status.",
		}, []string{"job", "status"}),
		jobDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "job_duration_seconds", Help: "Scheduled job execution time.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 15, 60, 300},
		}, []string{"job"}),
		schedulerLeader: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "scheduler_is_leader", Help: "1 while this worker holds the scheduler leader lock.",
		}),
		postgresAvailable: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "postgres_available", Help: "1 when the last PostgreSQL ping succeeded.",
		}),
	}
	wrapped.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.httpRequests, m.httpDuration, m.txRetries, m.jobRuns, m.jobDuration,
		m.schedulerLeader, m.postgresAvailable,
	)
	return m
}

// Register adds collectors owned by other packages (for example the pool statistics).
func (m *Metrics) Register(cs ...prometheus.Collector) { m.registerer.MustRegister(cs...) }

// ObserveHTTP records one finished request (used as an httpx.Observer).
func (m *Metrics) ObserveHTTP(r *http.Request, route string, status int, elapsed time.Duration) {
	m.httpRequests.WithLabelValues(route, r.Method, strconv.Itoa(status)).Inc()
	m.httpDuration.WithLabelValues(route, r.Method).Observe(elapsed.Seconds())
}

// ObserveTxRetry counts one transaction retry; reason is a SQLSTATE such as 40001.
func (m *Metrics) ObserveTxRetry(reason string) { m.txRetries.WithLabelValues(reason).Inc() }

// ObserveJob records one job execution.
func (m *Metrics) ObserveJob(job, status string, elapsed time.Duration) {
	m.jobRuns.WithLabelValues(job, status).Inc()
	m.jobDuration.WithLabelValues(job).Observe(elapsed.Seconds())
}

// SetLeader reports whether this process holds the scheduler leader lock.
func (m *Metrics) SetLeader(leader bool) { m.schedulerLeader.Set(boolValue(leader)) }

// PostgresPingInterval is how often WatchPostgres pings the database (docs/framework/09 §3).
const PostgresPingInterval = 15 * time.Second

// WatchPostgres keeps postgres_available up to date until ctx is cancelled.
func (m *Metrics) WatchPostgres(ctx context.Context, interval time.Duration, ping func(context.Context) error) {
	check := func() {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		m.postgresAvailable.Set(boolValue(ping(pctx) == nil))
	}
	check()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			check()
		}
	}
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Handler serves /metrics. A non-empty token requires "Authorization: Bearer <token>";
// config makes the token mandatory outside local.
func (m *Metrics) Handler(token string) http.Handler {
	h := promhttp.HandlerFor(m.gatherer, promhttp.HandlerOpts{})
	if token == "" {
		return h
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}
