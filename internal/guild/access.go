// 用途：查詢與鎖定公會職務，授權即時房間、公會聊天、配對與公告回應重放和隊伍操作。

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
	role, err := activeRole(ctx, sqlcgen.New(m.pool), guildID, p.AccountID)
	if err != nil {
		return realtime.RoomAccess{}, err
	}
	return realtime.RoomAccess{
		Allowed: domain.CanSubscribeRoom(role, officersOnly),
	}, nil
}

func activeRole(ctx context.Context, q *sqlcgen.Queries, guildID, accountID uuid.UUID) (domain.Role, error) {
	role, err := q.FindActiveGuildMemberRole(ctx, sqlcgen.FindActiveGuildMemberRoleParams{GuildID: guildID, AccountID: accountID})
	if db.IsNoRows(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("guild: 查詢現任職務失敗: %w", err)
	}
	return domain.Role(role), nil
}

func (m *Module) authorizeMatchReplay(ctx context.Context, p principal.Principal, guildID uuid.UUID) error {
	role, err := activeRole(ctx, sqlcgen.New(m.pool), guildID, p.AccountID)
	if err != nil {
		return err
	}
	return domain.RequireGuildOfficer(actorOf(p), role)
}

// authorizeMemberReplay 只要求目前仍是有效會員，與讀取公告列表的資格一致。
func (m *Module) authorizeMemberReplay(ctx context.Context, p principal.Principal, guildID uuid.UUID) error {
	role, err := activeRole(ctx, sqlcgen.New(m.pool), guildID, p.AccountID)
	if err != nil {
		return err
	}
	return domain.RequireGuildMember(actorOf(p), role)
}

// GetMemberRole 查詢現任職務，非成員與已停用的公會都視為找不到。
func (m *Module) GetMemberRole(ctx context.Context, q db.Querier, guildID, accountID uuid.UUID) (string, error) {
	role, err := activeRole(ctx, sqlcgen.New(q), guildID, accountID)
	if err != nil {
		return "", err
	}
	if !role.Valid() {
		return "", domain.ErrNotFound
	}
	return string(role), nil
}

// LockMemberRole 共用鎖定有效公會及指定成員，未加入或公會已停用的帳號不列入結果。
func (m *Module) LockMemberRole(ctx context.Context, tx db.Tx, guildID uuid.UUID, accountIDs ...uuid.UUID) (map[uuid.UUID]string, error) {
	q := sqlcgen.New(tx)
	roles := make(map[uuid.UUID]string)
	if _, err := q.GetActiveGuildForShare(ctx, guildID); db.IsNoRows(err) {
		return roles, nil
	} else if err != nil {
		return nil, fmt.Errorf("guild: 鎖定有效公會失敗: %w", err)
	}
	rows, err := q.ListMemberRolesForShare(ctx, sqlcgen.ListMemberRolesForShareParams{GuildID: guildID, AccountIds: accountIDs})
	if err != nil {
		return nil, fmt.Errorf("guild: 鎖定成員職務失敗: %w", err)
	}
	for _, row := range rows {
		roles[row.AccountID] = row.Role
	}
	return roles, nil
}
