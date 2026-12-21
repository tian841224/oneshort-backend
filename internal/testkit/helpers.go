// 用途：測試共用的本機 TLS 設定、假時鐘、追蹤記錄器、錯誤碼比對及並行測試工具。

package testkit

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// SetLocalTLSEnv 在測試暫存目錄準備 httptest 的憑證與私鑰，讓 config.Load 能載入本機 HTTPS 設定。
func SetLocalTLSEnv(t testing.TB) {
	t.Helper()
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	pair := srv.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	require.NoError(t, err)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0o600))
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600))

	t.Setenv("APP_ENV", "local")
	t.Setenv("DB_URL", "postgres://unused@localhost/x")
	t.Setenv("REDIS_URL", "redis://unused@localhost/0")
	t.Setenv("PIN_PEPPER", "test-pepper")
	t.Setenv("PARTY_PASSWORD_KEYS", "k1:YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE=")
	t.Setenv("DISCORD_CLIENT_ID", "test-discord-client-id")
	t.Setenv("DISCORD_CLIENT_SECRET", "test-discord-client-secret")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "")
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("ONESHORT_LOCAL_TLS_CERT_FILE", certFile)
	t.Setenv("ONESHORT_LOCAL_TLS_KEY_FILE", keyFile)
}

// Clock 是測試用、可手動調整的假時鐘。零值從固定時間點開始。
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// DefaultNow 是 NewClock 的起始時間：台北時間週一下午（以 UTC 表示）。
var DefaultNow = time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)

// NewClock 回傳從 DefaultNow 開始的 Clock。
func NewClock() *Clock { return &Clock{now: DefaultNow} }

// Now 實作 clock.Clock。
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now.IsZero() {
		c.now = DefaultNow
	}
	return c.now
}

// Set 把時鐘調到 t。
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

// Advance 把時鐘往後調 d。
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now.IsZero() {
		c.now = DefaultNow
	}
	c.now = c.now.Add(d)
}

// NewTraceRecorder 保留測試中的追蹤欄位與事件，不受部署環境的取樣或截短設定影響。
func NewTraceRecorder(t testing.TB) (trace.Tracer, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithRawSpanLimits(sdktrace.SpanLimits{
			AttributeCountLimit: sdktrace.DefaultAttributeCountLimit, AttributeValueLengthLimit: -1,
			EventCountLimit: sdktrace.DefaultEventCountLimit, AttributePerEventCountLimit: sdktrace.DefaultAttributePerEventCountLimit,
		}),
	)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, provider.Shutdown(ctx))
	})
	return provider.Tracer("test"), recorder
}

// RequireCode 斷言 err 是帶有指定錯誤碼的 *apperr.Error。
// 測試只比對錯誤碼，不比對訊息文字。
func RequireCode(t testing.TB, err error, code string) {
	t.Helper()
	require.Error(t, err)
	got := apperr.CodeOf(err)
	require.Equalf(t, code, got, "error = %v", err)
}

// RunConcurrently 同時啟動 n 個 goroutine 呼叫 fn(i)，並依順序回傳各自的錯誤。
// 用來測試互斥、名額上限與版本衝突等競爭狀況。
func RunConcurrently(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}()
	}
	close(start)
	wg.Wait()
	return errs
}
