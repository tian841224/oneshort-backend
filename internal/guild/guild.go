// Package guild 管理公會、入會申請、成員職務與公會即時房間授權。
//
// 用途：本檔案定義 guild 模組的依賴、Module 建構函式、跨模組身分介面與共用型別轉換。
package guild

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

type guildIdentity interface {
	LockSession(ctx context.Context, tx db.Tx, p principal.Principal) (principal.Principal, error)
	LockSessionWithAccounts(context.Context, db.Tx, principal.Principal, []uuid.UUID) (principal.Principal, error)
	LockAccounts(context.Context, db.Tx, []uuid.UUID) error
	LockCharacters(ctx context.Context, tx db.Tx, ids []uuid.UUID) ([]identity.Character, error)
	ListDiscordAccountIDs(context.Context, db.Querier, []uuid.UUID) ([]uuid.UUID, error)
}

type guildParties interface {
	EvictFromGuildParties(ctx context.Context, tx db.Tx, guildID, accountID uuid.UUID) error
	RevokeGuildManagement(ctx context.Context, tx db.Tx, guildIDs []uuid.UUID, accountID uuid.UUID) error
	CloseGuildParties(ctx context.Context, tx db.Tx, guildID uuid.UUID) error
	CreateGuildParties(context.Context, db.Tx, uuid.UUID, time.Time, []party.GuildPartyPlan) ([]uuid.UUID, error)
	ListGuildBossAssignments(context.Context, db.Querier, uuid.UUID, gamecalendar.Cycle) ([]uuid.UUID, error)
	ListAccountGuildSchedule(context.Context, db.Querier, uuid.UUID, uuid.UUID, time.Time, time.Time) ([]party.GuildScheduleItem, error)
}

type guildNotifier interface {
	Notify(context.Context, db.Tx, []messaging.Notification) error
}

// Deps 是建立 guild.Module 所需的依賴。
type Deps struct {
	Pool             *db.Pool
	Tx               db.TxRunner
	Clock            clock.Clock
	Logger           *slog.Logger
	Outbox           *outbox.Writer
	Identity         guildIdentity
	Limiter          *ratelimit.Limiter
	TrustedProxyHops int
	// Images 讀取並驗證公會圖示連結；只呼叫 New 的部分組裝可省略，需要時回傳 imagefetch.ErrUnreadable。
	Images imagefetch.Fetcher
}

// Module 是 guild 模組入口。
type Module struct {
	images    imagefetch.Fetcher
	pool      *db.Pool
	tx        db.TxRunner
	clock     clock.Clock
	logger    *slog.Logger
	outbox    *outbox.Writer
	identity  guildIdentity
	limiter   *ratelimit.Limiter
	proxyHops int
	parties   guildParties
	notifier  guildNotifier
}

// Wire 在公會與隊伍模組都建立後接上隊伍管理與個人通知。
func (m *Module) Wire(parties guildParties, notifier guildNotifier) {
	if parties == nil || notifier == nil {
		panic("guild: 隊伍管理與通知不可為 nil")
	}
	m.parties = parties
	m.notifier = notifier
}

// New 建立 guild.Module；必要依賴缺少時 panic（組裝錯誤，啟動即應失敗）。
func New(d Deps) *Module {
	if d.Pool == nil || d.Tx == nil || d.Clock == nil || d.Outbox == nil || d.Identity == nil || d.Limiter == nil {
		panic("guild: Pool、Tx、Clock、Outbox、Identity 與 Limiter 不可為 nil")
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	images := d.Images
	if images == nil {
		images = imagefetch.Unavailable()
	}
	return &Module{
		images:    images,
		pool:      d.Pool,
		tx:        d.Tx,
		clock:     d.Clock,
		logger:    logger.With(slog.String("module", "guild")),
		outbox:    d.Outbox,
		identity:  d.Identity,
		limiter:   d.Limiter,
		proxyHops: d.TrustedProxyHops,
	}
}

func actorOf(p principal.Principal) domain.Actor {
	return domain.Actor{
		HasSession:      p.HasSession(),
		IsMemberAccount: p.Kind == principal.KindMember,
		IsAdmin:         p.IsAdmin,
	}
}

func rehydrateGuild(row sqlcgen.GuildGuild) *domain.Guild {
	return domain.Rehydrate(domain.Snapshot{
		ID:              row.ID,
		Name:            row.Name,
		DescriptionHTML: row.DescriptionHtml,
		IconURL:         row.IconUrl,
		JoinMode:        domain.JoinMode(row.JoinMode),
		PasswordHash:    row.PasswordHash,
		Capacity:        row.Capacity,
		MinLevel:        row.MinLevel,
		IsActive:        row.IsActive,
		CreatedBy:       row.CreatedBy,
		CreatedAt:       row.CreatedAt,
		UpdatedAt:       row.UpdatedAt,
	})
}
