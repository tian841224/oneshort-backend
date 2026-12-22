// Package moderation 提供公開的系統公告、跑馬燈與問題回報。
//
// 用途：組裝公開內容查詢與問題回報提交。內容的發布與管理由獨立後台負責，不在本服務提供。
package moderation

import (
	"context"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type identityAccess interface {
	GetCurrentPrincipal(context.Context, db.Querier, principal.Principal) (principal.Principal, error)
	LockSession(context.Context, db.Tx, principal.Principal) (principal.Principal, error)
}

type Deps struct {
	Pool     db.Querier
	Tx       db.TxRunner
	Clock    clock.Clock
	Identity identityAccess
}

type Module struct {
	pool     db.Querier
	tx       db.TxRunner
	clock    clock.Clock
	identity identityAccess
}

// New 建立公開內容與問題回報模組。
func New(d Deps) *Module {
	if d.Pool == nil || d.Tx == nil || d.Clock == nil || d.Identity == nil {
		panic("moderation: 缺少必要依賴")
	}
	return &Module{pool: d.Pool, tx: d.Tx, clock: d.Clock, identity: d.Identity}
}
