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

// closeLocalSession 在撤銷時才取得 Gateway，因為它晚於 identity 建立，且 worker 沒有 Gateway。
func (c *Container) closeLocalSession(sessionID uuid.UUID) {
	if c.Gateway != nil {
		c.Gateway.CloseSession(sessionID)
	}
}

func (c *Container) closeLocalAccountSessions(accountID uuid.UUID) {
	if c.Gateway != nil {
		c.Gateway.CloseAccountSessions(accountID)
	}
}

// RunAPI 提供 HTTP 與 WebSocket 服務直到 ctx 被取消，接著停止接新請求並優雅關閉。
// 同時訂閱 rt:control 與 rt:events，即時反映 session 撤銷、私密訂閱撤銷與系統重新同步。
func (c *Container) RunAPI(ctx context.Context) error {
	handler, health, err := c.HTTPHandler()
	if err != nil {
		return err
	}
	rtCtx, stopRT := context.WithCancel(ctx)
	resync := func() {
		if c.Gateway != nil {
			c.Gateway.HandleResync(rtCtx)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = c.Control.Run(rtCtx, realtime.ControlHandlers{
			SessionRevoked:         c.closeLocalSession,
			AccountSessionsRevoked: c.closeLocalAccountSessions,
			SystemResync:           resync,
			Reset:                  resync,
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
	var closeGateway func(context.Context)
	if c.Gateway != nil {
		closeGateway = c.Gateway.Close
	}
	return c.serve(ctx, handler, health.StartDraining, closeGateway)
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
		errs <- c.serve(runCtx, mux, nil, nil)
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

// serve 啟動 HTTP 伺服器；ctx 取消時先呼叫 startDraining（讓 /readyz 回報不可用），
// 再讓 HTTP 優雅關閉與 closeAlongside 並行，共用同一個關機期限。兩個函式都可以是 nil。
func (c *Container) serve(ctx context.Context, handler http.Handler, startDraining func(), closeAlongside func(context.Context)) error {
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
		c.Logger.InfoContext(ctx, "HTTP 伺服器開始監聽", slog.String("addr", srv.Addr), slog.Bool("local_tls", c.Config.LocalTLS != nil))
		if err := c.listenAndServe(srv); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	c.Logger.InfoContext(ctx, "HTTP 伺服器關閉中")
	return drainThenShutdown(ctx, startDraining, srv.Shutdown, closeAlongside)
}

func (c *Container) listenAndServe(srv *http.Server) error {
	if c.Config.LocalTLS != nil {
		srv.TLSConfig = c.Config.LocalTLS
		return srv.ListenAndServeTLS("", "")
	}
	return srv.ListenAndServe()
}

// drainThenShutdown 先呼叫 startDraining（可為 nil）讓 /readyz 下線，再以 shutdownTogether 並行收尾。
func drainThenShutdown(ctx context.Context, startDraining func(), shutdown func(context.Context) error, alongside func(context.Context)) error {
	if startDraining != nil {
		startDraining()
	}
	return shutdownTogether(ctx, shutdown, alongside)
}

// shutdownTogether 以同一個關機期限同時執行 shutdown 與 alongside（可為 nil），兩者都結束才返回 shutdown 的錯誤。
// 期限從 ctx 脫離取消另外計時，收到停止訊號後仍有完整的收尾時間。
// WebSocket 是被接管的連線，http.Server.Shutdown 不會等它，所以要與連線收尾並行而不是循序相加。
func shutdownTogether(ctx context.Context, shutdown func(context.Context) error, alongside func(context.Context)) error {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	var wg sync.WaitGroup
	if alongside != nil {
		wg.Go(func() { alongside(shutdownCtx) })
	}
	err := shutdown(shutdownCtx)
	wg.Wait()
	return err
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
