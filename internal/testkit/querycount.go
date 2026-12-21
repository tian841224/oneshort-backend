// 用途：計算連線池實際送往資料庫的語句數，讓測試斷言交易內的來回次數不隨資料量成長。

package testkit

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// QueryCounter 是 pgx 的 tracer，每送出一道語句（含 BEGIN 與 COMMIT）加一。
type QueryCounter struct{ n atomic.Int64 }

// TraceQueryStart 實作 pgx.QueryTracer。
func (c *QueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

// TraceQueryEnd 實作 pgx.QueryTracer。
func (*QueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Reset 把計數歸零。
func (c *QueryCounter) Reset() { c.n.Store(0) }

// Count 回傳自上次歸零後送出的語句數。
func (c *QueryCounter) Count() int { return int(c.n.Load()) }

// NewCountingPool 以 base 的設定另開一個連到同一個資料庫的連線池並計算語句數，測試結束時自動關閉。
func NewCountingPool(t testing.TB, base *db.Pool) (*db.Pool, *QueryCounter) {
	t.Helper()
	counter := &QueryCounter{}
	cfg := base.Config()
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, counter
}
