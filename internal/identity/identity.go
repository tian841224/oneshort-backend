// Package identity 管理帳號、角色、登入方式、session 與封禁。
//
// 用途：本檔案定義 Module 與建構函式。寫入用例依功能群組分檔（例如 guest.go 建立訪客、
// session.go 解析與登出），唯讀查詢在 query.go，資格判斷在 policy.go，輸入值的業務規則在 domain.go，
// HTTP 在 http.go。
package identity

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// TelegramAdminID 是 Telegram 指令的固定系統作者，不列入會員人數。
const TelegramAdminID = "01900000-0000-7000-8000-000000000402"

// Bans 提供管理端的封禁操作。Ban 一起鎖定並核對操作者與目標，其餘方法由呼叫端先核對管理資格。
type Bans interface {
	Ban(ctx context.Context, tx db.Tx, p principal.Principal, input BanInput) (Ban, error)
	Unban(ctx context.Context, tx db.Tx, banID, adminID uuid.UUID) error
	ListBans(ctx context.Context, q db.Querier, filter BanFilter, req page.Request[BanCursor]) (page.Page[Ban], error)
}

// DiscordClient 定義 identity 對 Discord OAuth 外部服務所需的最小介面。
type DiscordClient interface {
	AuthorizeURL(state, codeChallenge string) string
	ExchangeAndIdentify(ctx context.Context, code, codeVerifier string) (discord.User, error)
}

// SessionBroadcaster 通知所有 api 實例某個 session 已撤銷或帳號快取已失效，讓各實例丟掉自己的 session 快取。
// 只在交易 commit 之後呼叫；失敗時其他實例最多在快取 TTL 後才得知。
type SessionBroadcaster interface {
	PublishSessionRevoked(ctx context.Context, sessionID uuid.UUID) error
	PublishAccountSessionsInvalidated(ctx context.Context, accountID uuid.UUID) error
}

// PINObserver 記錄 PIN 驗證失敗與節流事件的監控指標（快速登入與變更 PIN 共用）。
type PINObserver interface {
	ObservePINFailure()
	ObservePINThrottled(layer string)
}

// GuestLifecycleHook 在訪客帳號上鎖後結束隊伍身分，沿用呼叫端交易。
type GuestLifecycleHook interface {
	OnGuestExpired(ctx context.Context, tx db.Tx, accountID uuid.UUID) (leftParty bool, cancelledApplications int, err error)
}

// GuestPurgeHook 在刪除過期訪客前確認能否連帶清除其資料。
type GuestPurgeHook interface {
	OnGuestPurging(ctx context.Context, tx db.Tx, accountID uuid.UUID) (canPurge bool, err error)
}

// AccountMerger 在雙方帳號與角色鎖定後，沿用合併交易處理所屬模組的資料。
type AccountMerger interface {
	MergeAccounts(ctx context.Context, tx db.Tx, sourceID, targetID uuid.UUID) error
}

// PartyLifecycle 處理訪客退出、會員合併的阻擋條件與隊伍授權。
type PartyLifecycle interface {
	GuestLifecycleHook
	AccountMerger
	ListMergeBlockers(ctx context.Context, q db.Querier, sourceID, targetID uuid.UUID) ([]MergeBlocker, error)
}

// MessagingLifecycle 處理會員通知移轉、私訊離開與訪客訊息保留。
type MessagingLifecycle interface {
	GuestPurgeHook
	AccountMerger
	LeaveDirectRooms(ctx context.Context, tx db.Tx, accountID uuid.UUID) error
}

// ImageQuota 是讀取外部圖片前扣額度用的限流器，由 *ratelimit.Limiter 實作。
type ImageQuota interface {
	Allow(ctx context.Context, class ratelimit.Class, subject string) (ratelimit.Decision, error)
}

// Deps 是 identity 需要的平台元件；完整服務在 Wire 後透過 Validate 檢查必要依賴。
// Redis 可降級為單機記憶體；PINMetrics 與 key 前綴可依情境設定。
type Deps struct {
	Pool       db.Querier
	Tx         db.TxRunner
	Redis      redis.Cmdable
	Clock      clock.Clock
	Logger     *slog.Logger
	Sessions   SessionBroadcaster
	Outbox     *outbox.Writer
	PINMetrics PINObserver
	// PINThrottlePrefix 是 PIN 錯誤節流的 Redis key 前綴，空字串時使用預設值。
	PINThrottlePrefix string
	// PINPepper 是快速登入 PIN 雜湊用的伺服器端 pepper。
	PINPepper string
	// 完整服務必須提供 Discord 用戶端與 DiscordClientSecret。
	// 只呼叫 New 的部分組裝可省略用戶端，授權、登入及綁定在需要它時回傳 ErrDiscordUnavailable。
	Discord DiscordClient
	// DiscordClientSecret 用於簽章保護 Discord OAuth state cookie，避免使用者竄改 state 與 PKCE 資訊。
	DiscordClientSecret string
	// OAuthStatePrefix 是 Discord OAuth state 防重放的 Redis key 前綴，空字串時使用預設值。
	OAuthStatePrefix string
	// TrustedProxyHops 用來取得來源 IP 記在 session 上（環境設定 HTTP.TrustedProxyHops）。
	TrustedProxyHops int
	// Images 讀取並驗證角色頭像連結；只呼叫 New 的部分組裝可省略，需要時回傳 imagefetch.ErrUnreadable。
	Images imagefetch.Fetcher
	// Limiter 扣儲存新頭像連結時的讀取額度（ratelimit.MediaPreview）；只呼叫 New 的部分組裝可省略，此時不扣額度。
	Limiter ImageQuota
	// AllowDevSessions 控制是否允許呼叫開發用免 PIN 建立／切換 session 用例，僅本機環境可開啟。
	AllowDevSessions bool
}

// Module 是 identity 模組。
type Module struct {
	pool             db.Querier
	tx               db.TxRunner
	clock            clock.Clock
	logger           *slog.Logger
	broadcaster      SessionBroadcaster
	outbox           *outbox.Writer
	pinMetrics       PINObserver
	pinThrottle      *pinThrottle
	pinPepper        string
	discord          DiscordClient
	images           imagefetch.Fetcher
	imageQuota       ImageQuota
	oauthState       oauthStateCodec
	oauthStateGuard  *oauthStateGuard
	sessions         *sessionCache
	trustedProxyHops int
	allowDevSessions bool
	guilds           AccountMerger
	parties          PartyLifecycle
	messaging        MessagingLifecycle
	moderation       AccountMerger
}

// Wire 在服務開始前註冊會員合併、角色停用與訪客生命週期處理。
func (m *Module) Wire(guilds AccountMerger, parties PartyLifecycle, messaging MessagingLifecycle, moderation AccountMerger) {
	if guilds == nil || parties == nil || messaging == nil || moderation == nil {
		panic("identity: 會員合併與訪客生命週期處理不可為 nil")
	}
	m.guilds = guilds
	m.parties = parties
	m.messaging = messaging
	m.moderation = moderation
}

// Validate 檢查完整服務需要的依賴與帳號生命週期接線。
func (m *Module) Validate() error {
	if m.pool == nil || m.tx == nil || m.clock == nil ||
		m.broadcaster == nil || m.outbox == nil || m.pinPepper == "" ||
		m.discord == nil || len(m.oauthState.hmacKey) == 0 {
		return errors.New("identity: 完整服務依賴尚未齊全")
	}
	if m.guilds == nil || m.parties == nil || m.messaging == nil || m.moderation == nil {
		return errors.New("identity: 尚未設定會員合併與訪客生命週期處理")
	}
	return nil
}

// New 建立可組裝的模組；完整服務在 Wire 後呼叫 Validate，再開始處理請求。
func New(d Deps) *Module {
	logger := d.Logger.With(slog.String("module", "identity"))
	images := d.Images
	if images == nil {
		images = imagefetch.Unavailable()
	}
	return &Module{
		pool:             d.Pool,
		tx:               d.Tx,
		clock:            d.Clock,
		logger:           logger,
		broadcaster:      d.Sessions,
		outbox:           d.Outbox,
		pinMetrics:       d.PINMetrics,
		pinThrottle:      newPINThrottle(d.Redis, d.Clock, logger, d.PINThrottlePrefix),
		pinPepper:        d.PINPepper,
		discord:          d.Discord,
		images:           images,
		imageQuota:       d.Limiter,
		oauthState:       newOAuthStateCodec(d.DiscordClientSecret),
		oauthStateGuard:  newOAuthStateGuard(d.Redis, d.Clock, logger, d.OAuthStatePrefix),
		sessions:         newSessionCache(sessionCacheCapacity, sessionCacheTTL),
		trustedProxyHops: d.TrustedProxyHops,
		allowDevSessions: d.AllowDevSessions,
	}
}
