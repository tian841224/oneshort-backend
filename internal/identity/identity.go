// Package identity 是身分模組：帳號、角色、登入方式與 session。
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
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
)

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

// PINObserver 記錄快速登入 PIN 驗證失敗與節流事件的監控指標。
type PINObserver interface {
	ObservePINFailure()
	ObservePINThrottled(layer string)
}

// GuestMergeInput 是已鎖定並驗證的訪客與登入目標；收養時兩個角色 ID 相同。
type GuestMergeInput struct {
	GuestAccountID    uuid.UUID
	GuestCharacterID  uuid.UUID
	TargetAccountID   uuid.UUID
	TargetCharacterID uuid.UUID
	Result            *GuestMergeResult
}

// MergeParticipant 在登入交易內搬移自己擁有的訪客資料，不得另開交易或呼叫外部服務。
type MergeParticipant interface {
	MergeGuest(context.Context, db.Tx, GuestMergeInput) error
}

// PartyMerger 在帳號與角色已鎖定的交易內處理訪客隊伍，或判斷會員能否合併。
type PartyMerger interface {
	MergeParticipant
	ListMergeBlockers(ctx context.Context, q db.Querier, sourceID, targetID uuid.UUID) ([]MergeBlocker, error)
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
	// AllowDevSessions 控制是否允許呼叫開發用免 PIN 建立／切換 session 用例，僅本機環境可開啟。
	AllowDevSessions bool
}

// Module 是 identity 模組。
type Module struct {
	pool              db.Querier
	tx                db.TxRunner
	clock             clock.Clock
	logger            *slog.Logger
	broadcaster       SessionBroadcaster
	outbox            *outbox.Writer
	pinMetrics        PINObserver
	pinThrottle       *pinThrottle
	pinPepper         string
	discord           DiscordClient
	oauthState        oauthStateCodec
	oauthStateGuard   *oauthStateGuard
	sessions          *sessionCache
	trustedProxyHops  int
	allowDevSessions  bool
	mergeParticipants []MergeParticipant
	partyMerger       PartyMerger
}

// Wire 在開始服務前設定會員合併檢查，並依全域鎖順序註冊訪客資料搬移的參與者。
func (m *Module) Wire(parties PartyMerger, participants ...MergeParticipant) {
	if parties == nil {
		panic("identity: 隊伍合併處理不可為 nil")
	}
	for _, participant := range participants {
		if participant == nil {
			panic("identity: 合併參與者不可為 nil")
		}
	}
	m.mergeParticipants = append([]MergeParticipant{parties}, participants...)
	m.partyMerger = parties
}

// Validate 檢查完整服務需要的依賴與合併接線。
func (m *Module) Validate() error {
	if m.pool == nil || m.tx == nil || m.clock == nil ||
		m.broadcaster == nil || m.outbox == nil || m.pinPepper == "" ||
		m.discord == nil || len(m.oauthState.hmacKey) == 0 {
		return errors.New("identity: 完整服務依賴尚未齊全")
	}
	if m.partyMerger == nil {
		return errors.New("identity: 尚未設定會員合併檢查與訪客合併參與者")
	}
	return nil
}

// New 建立可組裝的模組；完整服務在 Wire 後呼叫 Validate，再開始處理請求。
func New(d Deps) *Module {
	logger := d.Logger.With(slog.String("module", "identity"))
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
		oauthState:       newOAuthStateCodec(d.DiscordClientSecret),
		oauthStateGuard:  newOAuthStateGuard(d.Redis, d.Clock, logger, d.OAuthStatePrefix),
		sessions:         newSessionCache(sessionCacheCapacity, sessionCacheTTL),
		trustedProxyHops: d.TrustedProxyHops,
		allowDevSessions: d.AllowDevSessions,
	}
}
