// Package app 是組裝層（composition root）：唯一知道所有模組的地方，負責把它們組起來。
//
// 用途：本檔案建立 Container，把平台元件（設定、log、資料庫、Redis、限流、監控）與各業務模組接在一起。
// 組裝順序：平台元件 → 各模組 New → 各模組 Wire → 檢查 →
// HTTP 伺服器／排程工作。
package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/trace"

	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/moderation"
	"github.com/tian841224/oneshort-backend/internal/moderation/telegram"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/stats"
)

// Container 存放平台元件與所有模組。
type Container struct {
	Config   config.Config
	Logger   *slog.Logger
	Tracer   trace.Tracer
	Clock    clock.Clock
	Pool     *db.Pool
	Tx       db.TxRunner
	Metrics  *observability.Metrics
	Migrator *db.Migrator
	Redis    *redis.Client
	Limiter  *ratelimit.Limiter
	// Images 是角色頭像與公會圖示共用的外部圖片讀取。
	Images imagefetch.Fetcher
	// Control 是 api 實例之間的控制頻道 rt:control（例如 session 撤銷）。
	Control *realtime.Control
	// Publisher 負責 commit 後直接發布即時事件到 rt:events（系統訊息、聊天與撤銷快速通道）。
	Publisher *realtime.Publisher
	// Gateway 管理本實例的 WebSocket 連線與房間訂閱。
	Gateway *realtime.Gateway
	// Outbox 在業務交易內寫入待派送的即時事件。
	Outbox *outbox.Writer
	// OutboxDispatcher 在 worker leader 上持續派送與清理 outbox 事件。
	OutboxDispatcher *outbox.Dispatcher
	// Idempotency 讀寫 Idempotency-Key 紀錄；交易開始時的登記由 db.Hooks 的 BeginHook 負責。
	Idempotency *idempotency.Store

	Catalog    *catalog.Module
	Guild      *guild.Module
	Identity   *identity.Module
	Messaging  *messaging.Module
	Moderation *moderation.Module
	Party      *party.Module
	Stats      *stats.Module

	// Resolver 把 session cookie 轉成登入者（principal），由 identity 實作。
	Resolver principal.Resolver
	// Contract 只在測試設定，核對 HTTP 綁定與回應是否符合路由宣告與 API 契約。
	Contract httpx.ContractChecker
}

// Platform 是 Build 需要由呼叫端提供的東西（測試會傳入測試資料庫與假時鐘）。
type Platform struct {
	Config   config.Config
	Logger   *slog.Logger
	Tracer   trace.Tracer
	Clock    clock.Clock
	Pool     *db.Pool
	Redis    *redis.Client
	Metrics  *observability.Metrics
	Discord  identity.DiscordClient
	Telegram moderation.TelegramSender
	// Images 讀取並驗證外部圖片連結；留空時使用正式的連外實作，測試注入 imagefetch.Fake。
	Images imagefetch.Fetcher

	// PresenceKey 供共用 Redis 的測試隔離在線租約與每日統計，留空時沿用全站預設值。
	PresenceKey string
	// Contract 只在測試設定，正式啟動留空。
	Contract httpx.ContractChecker
}

// Build 建立所有模組並把它們接在一起。
func Build(_ context.Context, p Platform) (*Container, error) {
	if p.Pool == nil || p.Redis == nil || p.Logger == nil || p.Clock == nil || p.Metrics == nil {
		return nil, errors.New("app: 平台依賴尚未齊全")
	}
	adminID, err := p.Config.TelegramAdminID()
	if err != nil {
		return nil, err
	}
	if adminID != 0 && p.Telegram == nil {
		p.Telegram = telegram.NewClient(p.Config.TelegramBotToken)
	}
	migrator, err := db.NewMigrator(p.Pool)
	if err != nil {
		return nil, err
	}
	tx := db.NewRunner(p.Pool, db.Hooks{
		Begin:   []db.BeginHook{idempotency.BeginHook(p.Clock)},
		OnRetry: p.Metrics.ObserveTxRetry,
	})
	c := &Container{
		Config:   p.Config,
		Logger:   p.Logger,
		Tracer:   p.Tracer,
		Clock:    p.Clock,
		Pool:     p.Pool,
		Tx:       tx,
		Metrics:  p.Metrics,
		Migrator: migrator,
		Redis:    p.Redis,
		Contract: p.Contract,
		Limiter: ratelimit.New(p.Redis, p.Clock, p.Logger, ratelimit.Hooks{
			OnReject:   func(class ratelimit.Class) { p.Metrics.ObserveRateLimitRejected(string(class)) },
			OnFallback: p.Metrics.ObserveRateLimitFallback,
		}),
		Control:          realtime.NewControl(p.Redis, p.Logger),
		Publisher:        realtime.NewPublisher(p.Redis, p.Clock, p.Logger, p.Metrics),
		OutboxDispatcher: outbox.NewDispatcher(p.Pool, tx, p.Redis, p.Clock, p.Logger, p.Metrics),
		Idempotency:      idempotency.NewStore(p.Pool, p.Clock).WithLogger(p.Logger),
	}
	c.Outbox = outbox.NewWriter(p.Clock, outbox.WithDirectPublisher(c.Publisher))
	c.Catalog = catalog.New(catalog.Deps{Pool: p.Pool, Tx: c.Tx, Logger: p.Logger})
	c.Images = p.Images
	if c.Images == nil {
		c.Images = imagefetch.New()
	}
	discordClient := p.Discord
	if discordClient == nil {
		discordClient = discord.NewHTTPClient(discord.ClientConfig{
			ClientID:     p.Config.DiscordClientID,
			ClientSecret: p.Config.DiscordClientSecret,
			RedirectURL:  p.Config.Environment.Discord.RedirectURL,
		})
	}
	c.Identity = identity.New(identity.Deps{
		Pool:   p.Pool,
		Tx:     c.Tx,
		Redis:  p.Redis,
		Clock:  p.Clock,
		Logger: p.Logger,
		Sessions: sessionBroadcaster{remote: c.Control, local: func() localSessions {
			if c.Gateway == nil {
				return nil
			}
			return c.Gateway
		}},
		Outbox:              c.Outbox,
		PINMetrics:          p.Metrics,
		PINPepper:           p.Config.PINPepper,
		Discord:             discordClient,
		DiscordClientSecret: p.Config.DiscordClientSecret,
		TrustedProxyHops:    p.Config.Environment.HTTP.TrustedProxyHops,
		AllowDevSessions:    p.Config.AppEnv.IsLocal(),
		Images:              c.Images,
		Limiter:             c.Limiter,
	})
	c.Resolver = c.Identity
	c.Messaging = messaging.New(messaging.Deps{
		Sessions:   c.Identity,
		ChatSender: c.Identity,
		Publisher:  c.Publisher,
		Pool:       p.Pool,
		Tx:         c.Tx,
		Outbox:     c.Outbox,
		Clock:      p.Clock,
		Logger:     p.Logger,
	})
	passwordKeys, err := crypto.ParseKeyring(p.Config.PartyPasswordKeys)
	if err != nil {
		_ = c.Close()
		// 設定載入時已驗證過格式；這裡只可能是組裝錯誤，不回傳由金鑰設定衍生的錯誤內容。
		return nil, errors.New("app: 無法建立隊伍密碼金鑰環，請檢查 PARTY_PASSWORD_KEYS")
	}
	c.Party = party.New(party.Deps{
		Pool:             p.Pool,
		Tx:               c.Tx,
		Clock:            p.Clock,
		Logger:           p.Logger,
		Outbox:           c.Outbox,
		Identity:         c.Identity,
		Messaging:        c.Messaging,
		Catalog:          c.Catalog,
		Limiter:          c.Limiter,
		PasswordKeys:     passwordKeys,
		TrustedProxyHops: p.Config.Environment.HTTP.TrustedProxyHops,
	})
	c.Guild = guild.New(guild.Deps{
		Pool:             p.Pool,
		Tx:               c.Tx,
		Clock:            p.Clock,
		Logger:           p.Logger,
		Outbox:           c.Outbox,
		Identity:         c.Identity,
		Limiter:          c.Limiter,
		TrustedProxyHops: p.Config.Environment.HTTP.TrustedProxyHops,
		Images:           c.Images,
	})
	c.Moderation = moderation.New(moderation.Deps{
		Logger: p.Logger,
		Telegram: moderation.TelegramConfig{
			AdminID:  adminID,
			Username: p.Config.TelegramBotUsername,
			Secret:   p.Config.TelegramWebhookSecret,
			Sender:   p.Telegram,
		},
		Pool:     p.Pool,
		Tx:       c.Tx,
		Clock:    p.Clock,
		Identity: c.Identity,
		Party:    c.Party,
		Guild:    c.Guild,
		Outbox:   c.Outbox,
	})
	c.Identity.Wire(c.Party, c.Messaging)
	c.Party.Wire(c.Guild)
	c.Messaging.Wire(c.Party, c.Guild)
	c.Guild.Wire(c.Party, c.Messaging)
	if err := c.Identity.Validate(); err != nil {
		_ = c.Close()
		return nil, err
	}
	c.Stats = stats.New(stats.Deps{
		Pool:        p.Pool,
		Tx:          c.Tx,
		Identity:    c.Identity,
		Redis:       p.Redis,
		Clock:       p.Clock,
		Logger:      p.Logger,
		Publisher:   c.Publisher,
		PresenceKey: p.PresenceKey,
	})
	ew := httpx.ErrorWriter{Logger: p.Logger}
	hops := p.Config.Environment.HTTP.TrustedProxyHops
	gw, err := realtime.NewGateway(realtime.GatewayConfig{
		Redis:           p.Redis,
		Clock:           p.Clock,
		Logger:          p.Logger,
		Resolver:        c.Resolver,
		Limiter:         c.Limiter,
		AllowedOrigins:  p.Config.Environment.HTTP.AllowedOrigins,
		ClientIPKey:     func(r *http.Request) string { return httpx.ClientKey(httpx.ClientIP(r, hops)) },
		WriteError:      ew.Write,
		OnResetSessions: c.Identity.ForgetAllSessions,
		Presence:        c.Stats,
		Authorizers:     slices.Concat(c.Party.Rooms(), c.Guild.Rooms(), c.Messaging.Rooms()),
		OpHandlers:      c.clientOps(),
		Metrics:         p.Metrics,
	})
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	c.Gateway = gw
	return c, nil
}

// Jobs 收集所有平台與模組的排程工作。
func (c *Container) Jobs() []scheduler.Job {
	return slices.Concat(
		c.OutboxDispatcher.Jobs(),
		c.Idempotency.Jobs(),
		c.Identity.Jobs(),
		c.Messaging.Jobs(),
		c.Party.Jobs(),
		c.Guild.Jobs(),
		c.Moderation.Jobs(),
		c.Stats.Jobs(),
		scheduler.RetentionJobs(c.Pool, c.Clock, c.Logger),
	)
}

// Close 釋放 Container 自己持有的資源（不含資料庫連線池與 Redis client，由呼叫端負責關閉）。
func (c *Container) Close() error {
	if c.Moderation != nil {
		c.Moderation.Close()
	}
	return c.Migrator.Close()
}
