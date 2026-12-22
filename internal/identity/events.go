// 用途：在角色異動交易內將 character.updated 即時事件寫入交易型 outbox，通知對應帳號更新畫面資料。

package identity

import (
	"context"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func (m *Module) enqueueCharacterUpdated(ctx context.Context, tx db.Tx, c Character) error {
	if m.outbox == nil {
		return nil
	}
	return m.outbox.Enqueue(ctx, tx, realtime.ToRoom(
		realtime.AccountRoom(c.AccountID),
		events.TypeCharacterUpdated,
		events.CharacterUpdated{
			CharacterID: c.ID,
			PlayerCode:  c.PlayerCode,
			Name:        c.Name,
			JobClassID:  c.JobClassID,
			Level:       c.Level,
			IsActive:    c.IsActive,
		},
	))
}
