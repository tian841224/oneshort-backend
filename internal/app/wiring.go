// Package app 是組裝層（composition root）：唯一知道所有模組的地方，負責把它們組起來。
//
// 用途：本檔案建立 Container，把平台元件（設定、log、資料庫、Redis、限流、監控）與各業務模組接在一起。
// 組裝順序（docs/framework/03 §2.6）：平台元件 → 各模組 New → 各模組 Wire → 檢查 →
// HTTP 伺服器／排程工作。
package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// Container 存放平台元件與所有模組。
type Container struct {
	Config   config.Config
	Logger   *slog.Logger
	Clock    clock.Clock
	Pool     *db.Pool
	Tx       db.TxRunner
	Metrics  *observability.Metrics
	Migrator *db.Migrator
	Redis    *redis.Client
	Limiter  *ratelimit.Limiter

	Catalog  *catalog.Module
	Identity *identity.Module

	// Resolver 把 session cookie 轉成登入者（principal）；nil 時所有請求都是匿名。
	Resolver principal.Resolver
}

// Platform 是 Build 需要由呼叫端提供的東西（測試會傳入測試資料庫與假時鐘）。
type Platform struct {
	Config  config.Config
	Logger  *slog.Logger
	Clock   clock.Clock
	Pool    *db.Pool
	Redis   *redis.Client
	Metrics *observability.Metrics
}

// Build 建立所有模組並把它們接在一起。
func Build(_ context.Context, p Platform) (*Container, error) {
	if p.Pool == nil || p.Redis == nil || p.Logger == nil || p.Clock == nil || p.Metrics == nil {
		return nil, errors.New("app: platform is incomplete")
	}
	migrator, err := db.NewMigrator(p.Pool)
	if err != nil {
		return nil, err
	}
	c := &Container{
		Config:   p.Config,
		Logger:   p.Logger,
		Clock:    p.Clock,
		Pool:     p.Pool,
		Tx:       db.NewRunner(p.Pool, db.Hooks{OnRetry: p.Metrics.ObserveTxRetry}),
		Metrics:  p.Metrics,
		Migrator: migrator,
		Redis:    p.Redis,
		Limiter: ratelimit.New(p.Redis, p.Clock, p.Logger, ratelimit.Hooks{
			OnReject:   func(class ratelimit.Class) { p.Metrics.ObserveRateLimitRejected(string(class)) },
			OnFallback: p.Metrics.ObserveRateLimitFallback,
		}),
	}
	c.Catalog = catalog.New(catalog.Deps{Pool: p.Pool, Tx: c.Tx, Logger: p.Logger})
	c.Identity = identity.New(identity.Deps{Tx: c.Tx, Clock: p.Clock, TrustedProxyHops: p.Config.Environment.HTTP.TrustedProxyHops})
	return c, nil
}

// Jobs 收集所有模組的排程工作。
func (c *Container) Jobs() []scheduler.Job {
	return nil
}

// Close 釋放 Container 自己持有的資源（不含資料庫連線池與 Redis client，由呼叫端負責關閉）。
func (c *Container) Close() error { return c.Migrator.Close() }
