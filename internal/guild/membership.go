// 用途：管理公會成員的職務、會長交接及離會。撤銷隊伍管理權與移出隊伍沿用公會交易。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// ChangeGuildRole 只允許會長調整其他成員的幹部職務。
func (m *Module) ChangeGuildRole(ctx context.Context, p principal.Principal, guildID, targetID uuid.UUID, role domain.Role) error {
	if !role.Assignable() {
		return domain.ErrInvalid
	}
	return m.changeRole(ctx, p, guildID, targetID, role)
}

// TransferLeadership 會長轉讓給其他現任成員後，自己留在公會擔任一般成員。
func (m *Module) TransferLeadership(ctx context.Context, p principal.Principal, guildID, targetID uuid.UUID) error {
	return m.changeRole(ctx, p, guildID, targetID, domain.RoleLeader)
}

func (m *Module) changeRole(ctx context.Context, p principal.Principal, guildID, targetID uuid.UUID, next domain.Role) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		row, fresh, err := m.lockGuild(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		roles, err := lockMemberRoles(ctx, q, guildID, fresh.AccountID, targetID)
		if err != nil {
			return err
		}
		agg := rehydrateGuild(row)
		if next == domain.RoleLeader {
			err = agg.Transfer(actorOf(fresh), fresh.AccountID, roles[fresh.AccountID], targetID, roles[targetID])
		} else {
			err = agg.ChangeRole(actorOf(fresh), roles[fresh.AccountID], targetID, roles[targetID], next)
		}
		if err != nil {
			return err
		}
		// 轉讓先降原會長，再升新會長，避免違反唯一索引。
		changes := agg.PullEvents()
		for _, change := range changes {
			e, ok := change.(domain.MemberRoleChanged)
			if !ok {
				return fmt.Errorf("guild: 非預期的職務事件 %T", change)
			}
			if e.LostManagement() {
				if err := m.parties.RevokeGuildManagement(ctx, tx, []uuid.UUID{guildID}, e.AccountID); err != nil {
					return err
				}
			}
			if err := setMemberRole(ctx, q, guildID, e.AccountID, e.Role); err != nil {
				return err
			}
		}
		if err := checkLeader(ctx, q, guildID); err != nil {
			return err
		}
		return m.publish(ctx, tx, changes, nil)
	})
}

// KickGuildMember 踢人與自行離會分開授權，即使目標是自己也不會改用離會權限。
func (m *Module) KickGuildMember(ctx context.Context, p principal.Principal, guildID, targetID uuid.UUID) error {
	return m.removeGuildMember(ctx, p, guildID, &targetID)
}

func (m *Module) LeaveGuild(ctx context.Context, p principal.Principal, guildID uuid.UUID) error {
	return m.removeGuildMember(ctx, p, guildID, nil)
}

func (m *Module) removeGuildMember(ctx context.Context, p principal.Principal, guildID uuid.UUID, kickTarget *uuid.UUID) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		row, fresh, err := m.lockGuild(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		targetID := fresh.AccountID
		var successorID uuid.UUID
		ids := []uuid.UUID{fresh.AccountID}
		if kickTarget != nil {
			targetID = *kickTarget
			ids = append(ids, targetID)
		} else {
			successorID, err = q.FindGuildSuccessor(ctx, sqlcgen.FindGuildSuccessorParams{GuildID: guildID, AccountID: fresh.AccountID})
			if err != nil && !db.IsNoRows(err) {
				return fmt.Errorf("guild: 查詢接任會長失敗: %w", err)
			}
			if err == nil {
				ids = append(ids, successorID)
			}
		}
		roles, err := lockMemberRoles(ctx, q, guildID, ids...)
		if err != nil {
			return err
		}
		agg := rehydrateGuild(row)
		if kickTarget != nil {
			err = agg.Kick(actorOf(fresh), roles[fresh.AccountID], targetID, roles[targetID])
		} else {
			err = agg.Leave(actorOf(fresh), fresh.AccountID, roles[fresh.AccountID], successorID, roles[successorID], m.clock.Now())
		}
		if err != nil {
			return err
		}
		if !agg.Snapshot().IsActive {
			return m.saveDisband(ctx, tx, agg, []uuid.UUID{fresh.AccountID})
		}
		if roles[targetID].IsOfficerOrHigher() {
			if err := m.parties.RevokeGuildManagement(ctx, tx, []uuid.UUID{guildID}, targetID); err != nil {
				return err
			}
		}
		n, err := q.DeleteGuildMember(ctx, sqlcgen.DeleteGuildMemberParams{GuildID: guildID, AccountID: targetID})
		if err != nil {
			return fmt.Errorf("guild: 移除公會成員失敗: %w", err)
		}
		if n != 1 {
			return domain.ErrMemberNotFound
		}
		if err := q.DeleteMemberWeeklyParticipations(ctx, sqlcgen.DeleteMemberWeeklyParticipationsParams{
			GuildIds: []uuid.UUID{guildID}, AccountID: targetID,
		}); err != nil {
			return fmt.Errorf("guild: 清除成員每週配對確認失敗: %w", err)
		}
		// 隊伍若因無人接任而關閉，不應再把離會者當作公會管理者撤銷一次。
		if err := m.parties.EvictFromGuildParties(ctx, tx, guildID, targetID); err != nil {
			return err
		}
		if successorID != uuid.Nil {
			if err := setMemberRole(ctx, q, guildID, successorID, domain.RoleLeader); err != nil {
				return err
			}
		}
		if err := checkLeader(ctx, q, guildID); err != nil {
			return err
		}
		return m.publish(ctx, tx, agg.PullEvents(), nil)
	})
}
