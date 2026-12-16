// 用途：公會寫入共用的鎖定與儲存操作。先鎖 session 所屬帳號，再鎖公會與相關成員。

package guild

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (m *Module) lockGuild(ctx context.Context, tx db.Tx, p principal.Principal, guildID uuid.UUID, related ...uuid.UUID) (sqlcgen.GuildGuild, principal.Principal, error) {
	fresh, err := m.identity.LockSessionWithAccounts(ctx, tx, p, related)
	if err != nil {
		return sqlcgen.GuildGuild{}, principal.Principal{}, err
	}
	row, err := sqlcgen.New(tx).GetGuildForUpdate(ctx, guildID)
	if db.IsNoRows(err) || (err == nil && !row.IsActive) {
		return sqlcgen.GuildGuild{}, principal.Principal{}, domain.ErrNotFound
	}
	if err != nil {
		return sqlcgen.GuildGuild{}, principal.Principal{}, fmt.Errorf("guild: 鎖定公會失敗: %w", err)
	}
	return row, fresh, nil
}

func lockCallerRole(ctx context.Context, q *sqlcgen.Queries, guildID, accountID uuid.UUID) (domain.Role, error) {
	row, err := q.FindGuildMemberForShare(ctx, sqlcgen.FindGuildMemberForShareParams{GuildID: guildID, AccountID: accountID})
	if db.IsNoRows(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("guild: 讀取操作者職務失敗: %w", err)
	}
	return domain.Role(row.Role), nil
}

func lockMemberRoles(ctx context.Context, q *sqlcgen.Queries, guildID uuid.UUID, ids ...uuid.UUID) (map[uuid.UUID]domain.Role, error) {
	rows, err := q.ListMemberRolesForUpdate(ctx, sqlcgen.ListMemberRolesForUpdateParams{GuildID: guildID, AccountIds: ids})
	if err != nil {
		return nil, fmt.Errorf("guild: 鎖定異動成員失敗: %w", err)
	}
	roles := make(map[uuid.UUID]domain.Role, len(rows))
	for _, row := range rows {
		roles[row.AccountID] = domain.Role(row.Role)
	}
	return roles, nil
}

func insertMember(ctx context.Context, q *sqlcgen.Queries, guildID, accountID uuid.UUID, now time.Time) error {
	err := q.InsertGuildMember(ctx, sqlcgen.InsertGuildMemberParams{
		GuildID: guildID, AccountID: accountID, Role: string(domain.RoleMember), JoinedAt: now,
	})
	if db.IsUniqueViolation(err, "guild_members_pk") {
		return domain.ErrAlreadyMember
	}
	if err != nil {
		return fmt.Errorf("guild: 新增公會成員失敗: %w", err)
	}
	return nil
}

func setMemberRole(ctx context.Context, q *sqlcgen.Queries, guildID, accountID uuid.UUID, role domain.Role) error {
	n, err := q.UpdateGuildMemberRole(ctx, sqlcgen.UpdateGuildMemberRoleParams{GuildID: guildID, AccountID: accountID, Role: string(role)})
	if err != nil {
		return fmt.Errorf("guild: 更新成員職務失敗: %w", err)
	}
	if n != 1 {
		return domain.ErrMemberNotFound
	}
	return nil
}

// 資料庫唯一索引限制最多一位會長。移除成員或改職務後，還需確認有效公會有會長。
func checkLeader(ctx context.Context, q *sqlcgen.Queries, guildIDs ...uuid.UUID) error {
	ok, err := q.HasGuildLeader(ctx, guildIDs)
	if err != nil {
		return fmt.Errorf("guild: 檢查會長失敗: %w", err)
	}
	if !ok {
		return fmt.Errorf("guild: 有效公會缺少會長")
	}
	return nil
}
