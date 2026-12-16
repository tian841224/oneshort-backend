// Package stats 提供會員總數、線上角色、即時在線連線數與每日在線峰值。
//
// 用途：以 Redis ZSET 記錄 WebSocket 連線的在線租約並實作 realtime.PresenceTracker，
// 支援 GET /stats/online 查詢與定時向 broadcast 房間推送 system.online_count。
package stats

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// 在線人數追蹤與廣播的預設常數。
const (
	// DefaultPresenceKey 是儲存全站 WebSocket 在線連線租約的 Redis ZSET key。
	DefaultPresenceKey = "stats:presence:conns"
	// DefaultPresenceLeaseTTL 是單條 WebSocket 連線在未續租前的在線租約有效期。
	DefaultPresenceLeaseTTL = 2 * time.Minute

	presenceKeyExtraTTL     = 30 * time.Second
	redisOpTimeout          = 500 * time.Millisecond
	onlineBroadcastInterval = 10 * time.Second
)

type identityReader interface {
	CountMembers(context.Context, db.Querier) (int64, error)
	ListOnlineCharacters(context.Context, db.Querier, []uuid.UUID, identity.OnlineCharacterFilter) ([]identity.OnlineCharacter, error)
}

// Deps 是 stats 模組需要的依賴與可選設定。
type Deps struct {
	Pool      db.Querier
	Tx        db.TxRunner
	Identity  identityReader
	Redis     *redis.Client
	Clock     clock.Clock
	Logger    *slog.Logger
	Publisher realtime.DirectPublisher

	// PresenceKey 與 PresenceLeaseTTL 為可選覆寫（供測試隔離 Redis key 或縮短過期時間）。
	PresenceKey      string
	PresenceLeaseTTL time.Duration
}

// Module 是 stats 模組，實作 realtime.PresenceTracker 並提供在線數查詢與排程廣播。
type Module struct {
	pool             db.Querier
	tx               db.TxRunner
	identity         identityReader
	summary          summaryCache
	activityUntil    atomic.Int64 // 下一次可標記活動的 Unix 秒
	rdb              *redis.Client
	clock            clock.Clock
	logger           *slog.Logger
	publisher        realtime.DirectPublisher
	presenceKey      string
	presenceLeaseTTL time.Duration

	broadcastMu        sync.Mutex
	hasLastBroadcast   bool
	lastBroadcastCount int64
	lastCharacters     [sha256.Size]byte
}

var _ realtime.PresenceTracker = (*Module)(nil)

// New 建立 stats 模組實例。
func New(d Deps) *Module {
	clk := d.Clock
	if clk == nil {
		clk = clock.System{}
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	presenceKey := d.PresenceKey
	if presenceKey == "" {
		presenceKey = DefaultPresenceKey
	}
	leaseTTL := d.PresenceLeaseTTL
	if leaseTTL <= 0 {
		leaseTTL = DefaultPresenceLeaseTTL
	}
	return &Module{
		pool:             d.Pool,
		tx:               d.Tx,
		identity:         d.Identity,
		summary:          summaryCache{gate: make(chan struct{}, 1)},
		rdb:              d.Redis,
		clock:            clk,
		logger:           logger.With(slog.String("module", "stats")),
		publisher:        d.Publisher,
		presenceKey:      presenceKey,
		presenceLeaseTTL: leaseTTL,
	}
}

// Register 登記一條新建立的 WebSocket 連線在線租約。
func (m *Module) Register(ctx context.Context, connID, sessionID uuid.UUID) error {
	return m.upsertPresence(ctx, connID, sessionID)
}

// Renew 延長指定 WebSocket 連線的在線租約。
func (m *Module) Renew(ctx context.Context, connID, sessionID uuid.UUID) error {
	return m.upsertPresence(ctx, connID, sessionID)
}

func (m *Module) upsertPresence(ctx context.Context, connID, sessionID uuid.UUID) error {
	if connID == uuid.Nil || m.rdb == nil {
		return nil
	}
	if _, _, err := m.updatePresence(ctx, "upsert", leaseMember(connID, sessionID)); err != nil {
		return fmt.Errorf("stats: 更新在線租約失敗: %w", err)
	}
	return nil
}

// Unregister 移除已關閉的 WebSocket 連線在線租約。
func (m *Module) Unregister(ctx context.Context, connID, sessionID uuid.UUID) error {
	if connID == uuid.Nil || m.rdb == nil {
		return nil
	}
	if _, _, err := m.updatePresence(ctx, "remove", leaseMember(connID, sessionID)); err != nil {
		return fmt.Errorf("stats: 移除在線租約失敗: %w", err)
	}
	return nil
}

// GetOnlineCount 唯讀查詢目前未過期的在線連線數；Redis 不可用時記錄警告並降級回傳 0。
func (m *Module) GetOnlineCount(ctx context.Context) int64 {
	if m.rdb == nil {
		return 0
	}
	nowMs := m.clock.Now().UnixMilli()
	rctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	defer cancel()

	keys := []string{m.presenceKey, m.presenceKey + ":observed"}
	count, err := countPresenceScript.RunRO(rctx, m.rdb, keys, nowMs).Int64()
	if err != nil {
		m.logger.WarnContext(ctx, "讀取在線人數失敗，降級回傳 0")
		return 0
	}
	return count
}

// BroadcastOnlineCount 清理已過期的連線租約並取得最新在線數；與上次推播數字不同時才發布到 broadcast 房間。
func (m *Module) BroadcastOnlineCount(ctx context.Context) error {
	if m.rdb == nil {
		return errors.New("stats: 未設定 Redis 用戶端")
	}
	count, now, err := m.updatePresence(ctx, "prune", "")
	if err != nil {
		return fmt.Errorf("stats: 清理並統計在線人數失敗: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	m.broadcastMu.Lock()
	defer m.broadcastMu.Unlock()
	if m.hasLastBroadcast && m.lastBroadcastCount == count {
		return nil
	}
	m.hasLastBroadcast = true
	m.lastBroadcastCount = count

	if m.publisher != nil {
		m.publisher.PublishDirect(ctx, realtime.DirectEvent{
			Room: realtime.RoomBroadcast,
			Type: events.TypeSystemOnlineCount,
			Data: events.SystemOnlineCount{OnlineCount: count},
			TS:   now.UTC(),
		})
	}
	return nil
}
