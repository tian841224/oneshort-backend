// Package identity 是身分模組：帳號、角色、登入方式與 session。
//
// 用途：本檔案定義 Module 與建構函式。寫入用例依功能群組分檔（例如 guest.go 建立訪客、
// session.go 解析與登出），唯讀查詢在 query.go，資格判斷在 policy.go，輸入值的業務規則在 domain.go，
// HTTP 在 http.go。
package identity

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// SessionBroadcaster 通知所有 api 實例某個 session 已撤銷或帳號快取已失效，讓各實例丟掉自己的 session 快取。
// 只在交易 commit 之後呼叫；失敗時其他實例最多在快取 TTL 後才得知。
type SessionBroadcaster interface {
	PublishSessionRevoked(ctx context.Context, sessionID uuid.UUID) error
	PublishAccountSessionsInvalidated(ctx context.Context, accountID uuid.UUID) error
}

// PINObserver 記錄快速登入 PIN 驗證失敗與節流事件的監控指標。
type PINObserver interface {
	ObservePINFailure()
	ObservePINThrottled(layer string)
}

// Deps 是 identity 需要的平台元件，Pool、Tx、Clock、Logger、Sessions、PINPepper 必填；
// Redis、PINMetrics 與 PINThrottlePrefix 可省略（Redis 為 nil 時 PIN 錯誤節流僅使用單機記憶體）。
type Deps struct {
	Pool       db.Querier
	Tx         db.TxRunner
	Redis      redis.Cmdable
	Clock      clock.Clock
	Logger     *slog.Logger
	Sessions   SessionBroadcaster
	PINMetrics PINObserver
	// PINThrottlePrefix 是 PIN 錯誤節流的 Redis key 前綴，空字串時使用預設值。
	PINThrottlePrefix string
	// PINPepper 是快速登入 PIN 雜湊用的伺服器端 pepper。
	PINPepper string
	// TrustedProxyHops 用來取得來源 IP 記在 session 上（環境設定 HTTP.TrustedProxyHops）。
	TrustedProxyHops int
}

// Module 是 identity 模組。
type Module struct {
	pool             db.Querier
	tx               db.TxRunner
	clock            clock.Clock
	logger           *slog.Logger
	broadcaster      SessionBroadcaster
	pinMetrics       PINObserver
	pinThrottle      *pinThrottle
	pinPepper        string
	sessions         *sessionCache
	trustedProxyHops int
}

// New 建立模組。
func New(d Deps) *Module {
	logger := d.Logger.With(slog.String("module", "identity"))
	return &Module{
		pool:             d.Pool,
		tx:               d.Tx,
		clock:            d.Clock,
		logger:           logger,
		broadcaster:      d.Sessions,
		pinMetrics:       d.PINMetrics,
		pinThrottle:      newPINThrottle(d.Redis, d.Clock, logger, d.PINThrottlePrefix),
		pinPepper:        d.PINPepper,
		sessions:         newSessionCache(sessionCacheCapacity, sessionCacheTTL),
		trustedProxyHops: d.TrustedProxyHops,
	}
}
