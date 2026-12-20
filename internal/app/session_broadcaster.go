// 用途：組裝 identity 的 session 撤銷廣播：先關閉本實例已撤銷 session 的 WebSocket，再經控制頻道通知其他實例。

package app

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
)

// localSessions 是本實例能直接關閉 WebSocket 連線的元件。
type localSessions interface {
	CloseSession(sessionID uuid.UUID)
}

// sessionBroadcaster 讓本實例的連線不依賴控制頻道：Redis 發布失敗時，被撤銷者在本實例上的連線也已關閉。
// local 在每次呼叫時取得，因為 Gateway 晚於 identity 建立，且 worker 沒有 Gateway。
type sessionBroadcaster struct {
	remote identity.SessionBroadcaster
	local  func() localSessions
}

func (b sessionBroadcaster) PublishSessionRevoked(ctx context.Context, sessionID uuid.UUID) error {
	if l := b.local(); l != nil {
		l.CloseSession(sessionID)
	}
	return b.remote.PublishSessionRevoked(ctx, sessionID)
}

func (b sessionBroadcaster) PublishAccountSessionsInvalidated(ctx context.Context, accountID uuid.UUID) error {
	return b.remote.PublishAccountSessionsInvalidated(ctx, accountID)
}
