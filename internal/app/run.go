// 用途：實際啟動並執行服務。RunAPI 跑 HTTP 伺服器、RunWorker 跑排程器、RunAll 兩者都跑；
// 收到停止訊號時會優雅關閉（先停止接新請求、等進行中的請求處理完）。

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
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/redisx"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// 關閉時等待進行中請求的時間上限；部署平台給的寬限期必須 >= 30 秒。
const shutdownTimeout = 15 * time.Second

// RunAPI 提供 HTTP 服務直到 ctx 被取消，接著停止接新請求並優雅關閉。
// 同時訂閱 rt:control，讓其他實例撤銷的 session 立即從本實例的快取移除。
func (c *Container) RunAPI(ctx context.Context) error {
	handler, health, err := c.HTTPHandler()
	if err != nil {
		return err
	}
	controlCtx, stopControl := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = c.Control.Run(controlCtx, realtime.ControlHandlers{
			SessionRevoked:             c.Identity.ForgetSession,
			AccountSessionsInvalidated: c.Identity.ForgetAccountSessions,
			Reset:                      c.Identity.ForgetAllSessions,
		})
	})
	defer func() {
		stopControl()
		wg.Wait()
	}()
	return c.serve(ctx, handler, health.StartDraining)
}

// RunWorker 執行排程器（選出 leader 並執行排程工作）直到 ctx 被取消，
// 同時在 config.HTTPAddr 提供 /livez 與 /metrics。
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

// RunAll 在同一個程序裡同時跑 API 與排程器（本機與小型部署用）。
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

// watchPostgres 在 ctx 存活期間定期更新 postgres_available 指標（資料庫是否連得上）。
func (c *Container) watchPostgres(ctx context.Context) {
	go c.Metrics.WatchPostgres(ctx, observability.PostgresPingInterval, c.Pool.Ping)
}

// watchRedis 在 ctx 存活期間定期更新 redis_available 指標（Redis 是否連得上）。
func (c *Container) watchRedis(ctx context.Context) {
	go c.Metrics.WatchRedis(ctx, observability.RedisPingInterval, redisx.Ping(c.Redis))
}

func (c *Container) newScheduler() (*scheduler.Scheduler, error) {
	return scheduler.New(c.Pool, c.Clock, c.Logger, c.Metrics, c.Jobs())
}

// serve 啟動 HTTP 伺服器；ctx 取消時先呼叫 drain（讓 /readyz 回報不可用），再優雅關閉。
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
		c.Logger.InfoContext(ctx, "HTTP 伺服器開始監聽", slog.String("addr", srv.Addr))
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
	c.Logger.InfoContext(ctx, "HTTP 伺服器關閉中")
	return srv.Shutdown(shutdownCtx)
}

// joinErrs 把 channel 裡所有非 nil 的錯誤合併成一個。
func joinErrs(ch <-chan error) error {
	var all []error
	for err := range ch {
		if err != nil {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}
