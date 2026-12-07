// Package messaging 管理使用者的個人通知、通知偏好設定與跨模組通知寫入。
//
// 用途：本檔案定義 messaging 模組的建構參數、Module 結構與跨模組公開資料型別。
package messaging

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type sessionLocker interface {
	LockSession(context.Context, db.Tx, principal.Principal) (principal.Principal, error)
}

// Deps 是建立 messaging.Module 所需的平台依賴。
type Deps struct {
	Pool        *db.Pool
	Tx          db.TxRunner
	Outbox      *outbox.Writer
	Clock       clock.Clock
	Logger      *slog.Logger
	LobbySender lobbySenderResolver
	Sessions    sessionLocker
	Publisher   realtime.DirectPublisher
}

// Module 是 messaging 模組入口，提供個人通知、通知偏好、排程清理與 HTTP 路由。
type Module struct {
	pool        *db.Pool
	tx          db.TxRunner
	outbox      *outbox.Writer
	clock       clock.Clock
	logger      *slog.Logger
	lobbySender lobbySenderResolver
	sessions    sessionLocker
	publisher   realtime.DirectPublisher
}

// New 建立 messaging.Module。
func New(d Deps) *Module {
	if d.Pool == nil || d.Tx == nil || d.Clock == nil {
		panic("messaging: Pool、Tx 與 Clock 不可為 nil")
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Module{
		pool:        d.Pool,
		tx:          d.Tx,
		outbox:      d.Outbox,
		clock:       d.Clock,
		lobbySender: d.LobbySender,
		sessions:    d.Sessions,
		publisher:   d.Publisher,
		logger:      logger.With(slog.String("module", "messaging")),
	}
}

// Notification 是其他模組透過 Notify 在交易內寫入個人通知的輸入項目。
type Notification struct {
	AccountID        uuid.UUID
	Type             NotificationType
	Data             any
	ActorCharacterID *uuid.UUID
}

// ActorProfile 是通知中觸發者角色的最新顯示資料。
type ActorProfile struct {
	ID         uuid.UUID `json:"id"`
	Code       *string   `json:"code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

// Preferences 是使用者的通知偏好設定。
type Preferences struct {
	PartyInvites      bool `json:"party_invites"`
	ApplicationStatus bool `json:"application_status"`
	DiscordDM         bool `json:"discord_dm"`
	Marketing         bool `json:"marketing"`
}
