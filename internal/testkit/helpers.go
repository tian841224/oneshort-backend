// 用途：測試共用的假時鐘、追蹤記錄器、錯誤碼比對及並行測試工具。

package testkit

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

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
