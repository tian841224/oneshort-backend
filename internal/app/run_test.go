// 用途：驗證伺服器的 HTTP 與 HTTPS 監聽，以及關機時 HTTP 伺服器關閉與其他資源（例如 WebSocket 連線）並行收尾、
// 共用同一個期限、兩者都結束才返回，且上層 ctx 已取消時仍有完整的收尾時間。

package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/config"
)

func TestListenAndServe_LocalTLS(t *testing.T) {
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	client := fixture.Client()
	client.Timeout = 5 * time.Second

	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			c := &Container{}
			c.Config.AppEnv = config.EnvLocal
			if scheme == "https" {
				c.Config.LocalTLS = fixture.TLS.Clone()
			}
			listening := make(chan string, 1)
			srv := &http.Server{
				Addr: "127.0.0.1:0",
				BaseContext: func(ln net.Listener) context.Context {
					listening <- ln.Addr().String()
					return t.Context()
				},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				}),
			}
			done := make(chan error, 1)
			go func() { done <- c.listenAndServe(srv) }()
			defer func() { _ = srv.Close() }()

			var addr string
			select {
			case addr = <-listening:
			case err := <-done:
				t.Fatalf("伺服器啟動失敗：%v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("等待伺服器監聽逾時")
			}

			get := func(protocol string) int {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, protocol+"://"+addr, nil)
				require.NoError(t, err)
				res, err := client.Do(req)
				require.NoError(t, err)
				require.NoError(t, res.Body.Close())
				return res.StatusCode
			}
			require.Equal(t, http.StatusNoContent, get(scheme))
			if scheme == "https" {
				require.Equal(t, http.StatusBadRequest, get("http"))
			}
			require.NoError(t, srv.Shutdown(t.Context()))
			require.ErrorIs(t, <-done, http.ErrServerClosed)
		})
	}
}

// waitOrTimeout 等待 ch 關閉；循序執行時對方永遠不會開始，以較短的逾時讓測試失敗而不是卡到關機期限。
func waitOrTimeout(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

func TestShutdownTogether_RunsConcurrentlyWithSharedDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // 收到停止訊號時上層 ctx 已取消

	shutdownStarted := make(chan struct{})
	alongsideStarted := make(chan struct{})
	var shutdownDeadline, alongsideDeadline time.Time
	var alongsideSawStart, alongsideFinished atomic.Bool
	before := time.Now()

	err := shutdownTogether(ctx,
		func(ctx context.Context) error {
			shutdownDeadline, _ = ctx.Deadline()
			require.NoError(t, ctx.Err(), "上層 ctx 取消不應縮短關機期限")
			close(shutdownStarted)
			if !waitOrTimeout(alongsideStarted) {
				return errors.New("並行收尾的工作沒有同時開始")
			}
			return nil
		},
		func(ctx context.Context) {
			alongsideDeadline, _ = ctx.Deadline()
			close(alongsideStarted)
			alongsideSawStart.Store(waitOrTimeout(shutdownStarted))
			// 比 shutdown 晚結束，確認會等兩者都完成才返回。
			time.Sleep(50 * time.Millisecond)
			alongsideFinished.Store(true)
		},
	)

	require.NoError(t, err)
	require.True(t, alongsideSawStart.Load(), "兩者必須同時進行")
	require.True(t, alongsideFinished.Load(), "必須等並行收尾的工作結束才返回")
	require.False(t, shutdownDeadline.IsZero())
	require.Equal(t, shutdownDeadline, alongsideDeadline, "兩者共用同一個期限")
	require.WithinDuration(t, before.Add(shutdownTimeout), shutdownDeadline, time.Second)
}

func TestShutdownTogether_ReturnsShutdownErrorAndAllowsNoAlongside(t *testing.T) {
	boom := errors.New("shutdown failed")
	err := shutdownTogether(t.Context(), func(context.Context) error { return boom }, nil)
	require.ErrorIs(t, err, boom)
}

// 停止時必須先讓 /readyz 下線，負載平衡器不再分派新請求後才開始關閉 HTTP 與 WebSocket。
func TestDrainThenShutdown_DrainsBeforeClosing(t *testing.T) {
	var order []string
	var mu sync.Mutex
	record := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, s)
	}

	err := drainThenShutdown(t.Context(),
		func() { record("drain") },
		func(context.Context) error { record("shutdown"); return nil },
		func(context.Context) { record("gateway") },
	)

	require.NoError(t, err)
	require.Len(t, order, 3)
	require.Equal(t, "drain", order[0])
	require.ElementsMatch(t, []string{"shutdown", "gateway"}, order[1:])
}
