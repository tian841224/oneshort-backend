// Package moderation 管理全站公告、跑馬燈、問題回報、封禁、隊伍及公會。
//
// 用途：組裝管理模組，網站授權使用目前帳號與 session，Telegram 使用獨立的系統帳號。
package moderation

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type identityAccess interface {
	identity.Bans
	CountMembers(context.Context, db.Querier) (int64, error)
	GetCurrentPrincipal(context.Context, db.Querier, principal.Principal) (principal.Principal, error)
	LockSession(context.Context, db.Tx, principal.Principal) (principal.Principal, error)
	LockSystemAdmin(context.Context, db.Tx, uuid.UUID) error
}

// TelegramSender 將管理指令的結果送回私訊，沒有話題時 threadID 為零。
type TelegramSender interface {
	Send(ctx context.Context, chatID, threadID int64, text string) error
}

// TelegramConfig 指定機器人能接受的唯一私訊來源。AdminID 為零時停用。
type TelegramConfig struct {
	AdminID  int64
	Username string
	Secret   string
	Sender   TelegramSender
}

type Deps struct {
	Pool     db.Querier
	Tx       db.TxRunner
	Clock    clock.Clock
	Identity identityAccess
	Party    *party.Module
	Guild    *guild.Module
	Outbox   *outbox.Writer
	Logger   *slog.Logger
	Telegram TelegramConfig
}

type Module struct {
	pool     db.Querier
	tx       db.TxRunner
	clock    clock.Clock
	identity identityAccess
	party    *party.Module
	guild    *guild.Module
	outbox   *outbox.Writer
	bot      *telegramBot
}

// New 建立管理模組，啟用 Telegram 時才需要傳送端。
func New(d Deps) *Module {
	if d.Pool == nil || d.Tx == nil || d.Clock == nil || d.Identity == nil || d.Party == nil || d.Guild == nil || d.Outbox == nil {
		panic("moderation: 缺少必要依賴")
	}
	return &Module{
		pool: d.Pool, tx: d.Tx, clock: d.Clock, identity: d.Identity, outbox: d.Outbox,
		party: d.Party, guild: d.Guild, bot: newTelegramBot(d.Telegram, d.Logger),
	}
}

func (m *Module) checkAdmin(ctx context.Context, q db.Querier, p principal.Principal) error {
	fresh, err := m.identity.GetCurrentPrincipal(ctx, q, p)
	if err != nil {
		return err
	}
	return canManageSite(fresh)
}

func (m *Module) authorizeReplay(ctx context.Context, p principal.Principal) error {
	return m.checkAdmin(ctx, m.pool, p)
}

func (m *Module) readAdmin(ctx context.Context, p principal.Principal, read db.TxFunc) error {
	return m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := m.checkAdmin(ctx, tx, p); err != nil {
			return err
		}
		return read(ctx, tx)
	})
}

type adminWrite func(context.Context, db.Tx, uuid.UUID) error

// 先鎖管理員帳號並重驗 session，才可在同一筆交易中鎖定要異動的資料。
func (m *Module) writeAdmin(ctx context.Context, p principal.Principal, write adminWrite) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := canManageSite(fresh); err != nil {
			return err
		}
		return write(ctx, tx, fresh.AccountID)
	})
}

// 公告與跑馬燈各自鎖定整個集合，集合空白時仍能序列化第一次寫入。
func (m *Module) writeContent(ctx context.Context, p principal.Principal, lock func(*sqlcgen.Queries, context.Context) error, write adminWrite) error {
	return m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		if err := lock(sqlcgen.New(tx), ctx); err != nil {
			return err
		}
		return write(ctx, tx, adminID)
	})
}
