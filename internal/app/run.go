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

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/redisx"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// 關閉時等待進行中請求的時間上限；部署平台給的寬限期必須 >= 30 秒。
const shutdownTimeout = 15 * time.Second

// RunAPI 提供 HTTP 與 WebSocket 服務直到 ctx 被取消，接著停止接新請求並優雅關閉。
// 同時訂閱 rt:control 與 rt:events，即時反映 session 撤銷、私密訂閱撤銷與系統重新同步。
func (c *Container) RunAPI(ctx context.Context) error {
	handler, health, err := c.HTTPHandler()
	if err != nil {
		return err
	}
	rtCtx, stopRT := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = c.Control.Run(rtCtx, realtime.ControlHandlers{
			SessionRevoked: func(sessionID uuid.UUID) {
				c.Identity.ForgetSession(sessionID)
				if c.Gateway != nil {
					c.Gateway.CloseSession(sessionID)
				}
			},
			AccountSessionsInvalidated: c.Identity.ForgetAccountSessions,
			SystemResync: func() {
				if c.Gateway != nil {
					c.Gateway.HandleResync(rtCtx)
				}
			},
			Reset: c.Identity.ForgetAllSessions,
		})
	})
	if c.Gateway != nil {
		wg.Go(func() {
			_ = c.Gateway.Run(rtCtx)
		})
	}
	defer func() {
		stopRT()
		wg.Wait()
	}()
	drain := func() {
		health.StartDraining()
		if c.Gateway != nil {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
			defer cancel()
			c.Gateway.Close(closeCtx)
		}
	}
	return c.serve(ctx, handler, drain)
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

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer cancel()
		errs <- s.Run(runCtx)
	}()
	go func() {
		defer wg.Done()
		defer cancel()
		errs <- c.serve(runCtx, mux, func() {})
	}()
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
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer cancel()
		errs <- s.Run(runCtx)
	}()
	go func() {
		defer wg.Done()
		defer cancel()
		errs <- c.RunAPI(runCtx)
	}()
	wg.Wait()
	close(errs)
	return joinErrs(errs)
}

// startWatchers 在獨立的取消生命週期內定期更新資料庫與 Redis 可用性指標，
// 回傳的 stop 函式會取消並等待兩個背景 goroutine 結束，避免與連線關閉競態。
func (c *Container) startWatchers(ctx context.Context) func() {
	watchCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		c.Metrics.WatchPostgres(watchCtx, observability.PostgresPingInterval, c.Pool.Ping)
	}()
	go func() {
		defer wg.Done()
		c.Metrics.WatchRedis(watchCtx, observability.RedisPingInterval, redisx.Ping(c.Redis))
	}()
	return func() {
		cancel()
		wg.Wait()
	}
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
