// 用途：實作即時 gateway 的公會房間授權（guild:{id} 與 guild:{id}:officers）。

package guild

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// Rooms 提供由公會模組授權的即時房間。
func (m *Module) Rooms() []realtime.RoomAuthorizer { return []realtime.RoomAuthorizer{m} }

// Prefix 回傳公會房間前綴。
func (m *Module) Prefix() string { return realtime.RoomPrefixGuild }

// Authorize 檢查呼叫者是否具備訂閱 guild:{id}（成員）或 guild:{id}:officers（會長／幹部）的資格。
func (m *Module) Authorize(ctx context.Context, p principal.Principal, roomID string) (realtime.RoomAccess, error) {
	if !p.HasSession() {
		return realtime.RoomAccess{}, nil
	}
	rawID, officersOnly := strings.CutSuffix(roomID, ":officers")
	guildID, err := uuid.Parse(rawID)
	if err != nil || guildID == uuid.Nil || guildID.String() != rawID {
		return realtime.RoomAccess{}, nil
	}
	roleStr, err := sqlcgen.New(m.pool).FindActiveGuildMemberRole(ctx, sqlcgen.FindActiveGuildMemberRoleParams{
		GuildID:   guildID,
		AccountID: p.AccountID,
	})
	if db.IsNoRows(err) {
		return realtime.RoomAccess{}, nil
	}
	if err != nil {
		return realtime.RoomAccess{}, fmt.Errorf("guild.Authorize: 查詢公會房間資格失敗: %w", err)
	}
	return realtime.RoomAccess{
		Allowed: domain.CanSubscribeRoom(domain.Role(roleStr), officersOnly),
	}, nil
}
