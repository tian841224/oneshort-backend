// Package guild 管理公會：建立、列表、詳情、設定更新、解散與公會即時房間授權。
//
// 用途：本檔案定義 guild 模組的依賴、Module 建構函式、跨模組身分介面與共用型別轉換。
// 領域不變量與授權規則在 domain/；寫入用例按功能分檔（create.go、update.go、disband.go），
// 唯讀查詢在 query.go，即時授權在 access.go，HTTP 轉接在 http.go。
package guild

import (
	"context"
	"log/slog"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type guildIdentity interface {
	LockSession(ctx context.Context, tx db.Tx, p principal.Principal) (principal.Principal, error)
}

// Deps 是建立 guild.Module 所需的依賴。
type Deps struct {
	Pool     *db.Pool
	Tx       db.TxRunner
	Clock    clock.Clock
	Logger   *slog.Logger
	Outbox   *outbox.Writer
	Identity guildIdentity
}

// Module 是 guild 模組入口。
type Module struct {
	pool     *db.Pool
	tx       db.TxRunner
	clock    clock.Clock
	logger   *slog.Logger
	outbox   *outbox.Writer
	identity guildIdentity
}

// New 建立 guild.Module；必要依賴缺少時 panic（組裝錯誤，啟動即應失敗）。
func New(d Deps) *Module {
	if d.Pool == nil || d.Tx == nil || d.Clock == nil || d.Outbox == nil || d.Identity == nil {
		panic("guild: Pool、Tx、Clock、Outbox 與 Identity 不可為 nil")
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Module{
		pool:     d.Pool,
		tx:       d.Tx,
		clock:    d.Clock,
		logger:   logger.With(slog.String("module", "guild")),
		outbox:   d.Outbox,
		identity: d.Identity,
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
