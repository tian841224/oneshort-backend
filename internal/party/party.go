// Package party 管理隊伍：建立與查詢、申請、成員與席位管理、設定及密碼檢視授權。
//
// 用途：本檔案定義 party 模組的建構參數與 Module。規則在 domain/（聚合與 PartyPolicy），
// 寫入用例按操作分檔，唯讀查詢在 query.go，HTTP 在 http.go。
package party

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

type partyMessaging interface {
	Notify(context.Context, db.Tx, []messaging.Notification) error
	DeletePartiesChat(context.Context, db.Tx, []uuid.UUID) error
}

type partyGuild interface {
	LockMemberRole(context.Context, db.Tx, uuid.UUID, ...uuid.UUID) (map[uuid.UUID]string, error)
	RemoveMatchRunPartyLinks(context.Context, db.Tx, []uuid.UUID) error
}

type partyIdentity interface {
	LockSession(context.Context, db.Tx, principal.Principal) (principal.Principal, error)
	LockSessionWithAccounts(context.Context, db.Tx, principal.Principal, []uuid.UUID) (principal.Principal, error)
	LockOwnedCharacter(context.Context, db.Tx, principal.Principal, uuid.UUID) (identity.Character, principal.Principal, error)
	LockOwnedCharacters(context.Context, db.Tx, principal.Principal, []uuid.UUID) (principal.Principal, error)
	LockCharacterShared(context.Context, db.Tx, uuid.UUID) (identity.Character, error)
	LockCharacters(context.Context, db.Tx, []uuid.UUID) ([]identity.Character, error)
	HasDiscordIdentity(context.Context, db.Querier, uuid.UUID) (bool, error)
	ListDiscordAccountIDs(context.Context, db.Querier, []uuid.UUID) ([]uuid.UUID, error)
}

// Deps 是建立 party.Module 所需的依賴。
type Deps struct {
	Pool      *db.Pool
	Tx        db.TxRunner
	Clock     clock.Clock
	Logger    *slog.Logger
	Outbox    *outbox.Writer
	Identity  partyIdentity
	Messaging partyMessaging
	Catalog   *catalog.Module
	Limiter   *ratelimit.Limiter
	// PasswordKeys 加密隊伍密碼；密文以隊伍 ID 綁定，不能搬到別的隊伍。
	PasswordKeys *crypto.Keyring
	// TrustedProxyHops 決定如何從 X-Forwarded-For 取得來源 IP（密碼限流以 IP 計算）。
	TrustedProxyHops int
}

// Module 是 party 模組入口。
type Module struct {
	pool         *db.Pool
	tx           db.TxRunner
	clock        clock.Clock
	logger       *slog.Logger
	outbox       *outbox.Writer
	identity     partyIdentity
	guild        partyGuild
	messaging    partyMessaging
	catalog      *catalog.Module
	limiter      *ratelimit.Limiter
	passwordKeys *crypto.Keyring
	proxyHops    int
}

// Wire 在組裝時接上公會模組，由公會鎖定最新會員資格。
func (m *Module) Wire(guild partyGuild) {
	if guild == nil {
		panic("party: Guild 不可為 nil")
	}
	m.guild = guild
}

// New 建立 party.Module；必要依賴缺少時 panic（組裝錯誤，啟動就該失敗）。
func New(d Deps) *Module {
	if d.Pool == nil || d.Tx == nil || d.Clock == nil || d.Outbox == nil || d.Identity == nil || d.Messaging == nil ||
		d.Catalog == nil || d.Limiter == nil || d.PasswordKeys == nil {
		panic("party: Pool、Tx、Clock、Outbox、Identity、Messaging、Catalog、Limiter 與 PasswordKeys 不可為 nil")
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Module{
		pool:         d.Pool,
		tx:           d.Tx,
		clock:        d.Clock,
		logger:       logger.With(slog.String("module", "party")),
		outbox:       d.Outbox,
		identity:     d.Identity,
		messaging:    d.Messaging,
		catalog:      d.Catalog,
		limiter:      d.Limiter,
		passwordKeys: d.PasswordKeys,
		proxyHops:    d.TrustedProxyHops,
	}
}
