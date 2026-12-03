// Package redisx 負責建立 Redis 連線（docs/framework/01、docs/design/01 §2）。
//
// 用途：本檔案依 REDIS_URL 開一個 go-redis client，設定較短的逾時，讓 Redis 有問題時
// 呼叫端（限流、之後的即時推播）能很快失敗並改走退回方案，而不是卡住請求。
// Redis 只放可以隨時清空的資料，連不上時服務照常運作，所以啟動時連不上不算失敗。
package redisx

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// 連線逾時。Redis 與後端在同一個區域（docs/framework/10），正常延遲在幾毫秒內，
// 超過這些時間就當成 Redis 有問題，交給呼叫端的退回方案處理。
const (
	dialTimeout  = time.Second
	readTimeout  = 500 * time.Millisecond
	writeTimeout = 500 * time.Millisecond
)

// Open 依連線字串（redis:// 或 rediss://）建立 client。只解析設定、不實際連線，
// 所以 Redis 暫時連不上時程式仍可啟動。name 是在 Redis 端看到的連線名稱。
func Open(rawURL, name string) (*redis.Client, error) {
	opts, err := redis.ParseURL(rawURL)
	if err != nil {
		// 錯誤訊息不能帶出網址本身，因為裡面可能有密碼。
		return nil, fmt.Errorf("redisx: REDIS_URL is not a valid redis:// URL")
	}
	opts.ClientName = name
	opts.DialTimeout = dialTimeout
	opts.ReadTimeout = readTimeout
	opts.WriteTimeout = writeTimeout
	return redis.NewClient(opts), nil
}

// Ping 檢查 Redis 是否可用（給監控指標 redis_available 使用）。
func Ping(c *redis.Client) func(context.Context) error {
	return func(ctx context.Context) error { return c.Ping(ctx).Err() }
}
