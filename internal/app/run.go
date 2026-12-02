package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// Shutdown budget (docs/framework/09 §5): the platform grace period must be >= 30 s.
const shutdownTimeout = 15 * time.Second

// RunAPI serves HTTP until ctx is cancelled, then drains and shuts down gracefully.
func (c *Container) RunAPI(ctx context.Context) error {
	handler, health, err := c.HTTPHandler()
	if err != nil {
		return err
	}
	return c.serve(ctx, handler, health.StartDraining)
}

// RunWorker runs the scheduler (leader election + jobs) until ctx is cancelled, and
// serves /livez and /metrics on config.HTTPAddr.
func (c *Container) RunWorker(ctx context.Context) error {
	s, err := c.newScheduler()
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if s.IsLeader() {
			_, _ = w.Write([]byte(`{"status":"ok","leader":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","leader":false}`))
	})
	mux.Handle("GET /metrics", c.Metrics.Handler(c.Config.MetricsBearerToken))

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs <- s.Run(ctx) }()
	go func() { defer wg.Done(); errs <- c.serve(ctx, mux, func() {}) }()
	wg.Wait()
	close(errs)
	return joinErrs(errs)
}

// RunAll runs the API and the worker scheduler in one process (local and small deployments).
func (c *Container) RunAll(ctx context.Context) error {
	s, err := c.newScheduler()
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs <- s.Run(ctx) }()
	go func() { defer wg.Done(); errs <- c.RunAPI(ctx) }()
	wg.Wait()
	close(errs)
	return joinErrs(errs)
}

// watchPostgres keeps the postgres_available metric fresh while ctx is alive.
func (c *Container) watchPostgres(ctx context.Context) {
	go c.Metrics.WatchPostgres(ctx, observability.PostgresPingInterval, c.Pool.Ping)
}

func (c *Container) newScheduler() (*scheduler.Scheduler, error) {
	return scheduler.New(c.Pool, c.Clock, c.Logger, c.Metrics, c.Jobs())
}

func (c *Container) serve(ctx context.Context, handler http.Handler, drain func()) error {
	srv := &http.Server{
		Addr:              config.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		c.Logger.InfoContext(ctx, "http server listening", slog.String("addr", srv.Addr))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	drain()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	c.Logger.InfoContext(ctx, "http server shutting down")
	return srv.Shutdown(shutdownCtx)
}

func joinErrs(ch <-chan error) error {
	var all []error
	for err := range ch {
		if err != nil {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}
