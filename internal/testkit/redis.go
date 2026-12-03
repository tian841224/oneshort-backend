// 用途：整合測試用的 Redis 連線。連到 ONESHORT_TEST_REDIS_URL（沒設時用本機預設值），
// 連不上時測試直接失敗、不會略過（docs/framework/08 §3）。
// 測試之間共用同一個 Redis，所以每個測試要用自己的 key（例如帶隨機 UUID），不要清空整個 Redis。

package testkit

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/redisx"
)

// EnvRedisURL 是環境變數名稱，指向測試用的 Redis（CI：service container；本機：compose 或 redis-server）。
const EnvRedisURL = "ONESHORT_TEST_REDIS_URL"

// DefaultRedisURL 是沒設 EnvRedisURL 時的預設值：deploy/compose.local.yaml 啟動的 Redis。
const DefaultRedisURL = "redis://localhost:6379/0"

// NewRedis 回傳連到測試 Redis 的 client，測試結束時自動關閉。
func NewRedis(t testing.TB) *redis.Client {
	t.Helper()
	u := os.Getenv(EnvRedisURL)
	if u == "" {
		u = DefaultRedisURL
	}
	c, err := redisx.Open(u, "oneshort-test")
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, c.Ping(ctx).Err(), "testkit: cannot reach Redis at %s (set %s)", EnvRedisURL, EnvRedisURL)
	return c
}
