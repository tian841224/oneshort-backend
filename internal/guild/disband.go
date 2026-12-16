// 用途：會長解散與管理員強制解散公會，共用關團、停用、移除成員、通知與撤銷訂閱的流程。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// DisbandGuild 停用指定公會並移除所有成員與即時訂閱；只限會長執行。
func (m *Module) DisbandGuild(ctx context.Context, p principal.Principal, guildID uuid.UUID) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	if p.Kind != principal.KindMember {
		return apperr.ErrMemberRequired
	}
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		row, fresh, err := m.lockGuild(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		memberIDs, callerRole, err := lockDisbandMembers(ctx, tx, guildID, fresh.AccountID)
		if err != nil {
			return err
		}
		if err := domain.CanDisband(actorOf(fresh), row.IsActive, callerRole); err != nil {
			return err
		}
		return m.disbandLockedGuild(ctx, tx, row, memberIDs)
	})
}

// ForceDisband 沿用呼叫端已鎖定帳號並核對管理資格的交易，公會不存在或已停用時直接成功。
func (m *Module) ForceDisband(ctx context.Context, tx db.Tx, guildID, adminAccountID uuid.UUID) error {
	if adminAccountID == uuid.Nil {
		return apperr.ErrAdminRequired
	}
	row, err := sqlcgen.New(tx).GetGuildForUpdate(ctx, guildID)
	if db.IsNoRows(err) || (err == nil && !row.IsActive) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("guild.ForceDisband: 鎖定公會失敗: %w", err)
	}
	memberIDs, _, err := lockDisbandMembers(ctx, tx, guildID, adminAccountID)
	if err != nil {
		return err
	}
	return m.disbandLockedGuild(ctx, tx, row, memberIDs)
}

func lockDisbandMembers(ctx context.Context, tx db.Tx, guildID, actorID uuid.UUID) ([]uuid.UUID, domain.Role, error) {
	members, err := sqlcgen.New(tx).ListGuildMembersForUpdate(ctx, guildID)
	if err != nil {
		return nil, "", fmt.Errorf("guild: 鎖定公會成員失敗: %w", err)
	}
	var role domain.Role
	ids := make([]uuid.UUID, len(members))
	for i, member := range members {
		ids[i] = member.AccountID
		if member.AccountID == actorID {
			role = domain.Role(member.Role)
		}
	}
	return ids, role, nil
}

func (m *Module) disbandLockedGuild(ctx context.Context, tx db.Tx, row sqlcgen.GuildGuild, memberIDs []uuid.UUID) error {
	agg := rehydrateGuild(row)
	if err := agg.Disband(m.clock.Now()); err != nil {
		return err
	}
	return m.saveDisband(ctx, tx, agg, memberIDs)
}

// 解散和最後一位會長離會共用此流程。先關閉隊伍，讓隊伍模組還能查到受影響的成員。
func (m *Module) saveDisband(ctx context.Context, tx db.Tx, agg *domain.Guild, memberIDs []uuid.UUID) error {
	snap := agg.Snapshot()
	if err := m.parties.CloseGuildParties(ctx, tx, snap.ID); err != nil {
		return err
	}
	q := sqlcgen.New(tx)
	if err := q.CancelGuildJoinRequests(ctx, sqlcgen.CancelGuildJoinRequestsParams{
		GuildID: snap.ID, DecidedAt: snap.UpdatedAt,
	}); err != nil {
		return fmt.Errorf("guild: 取消公會待審申請失敗: %w", err)
	}
	n, err := q.DeactivateGuild(ctx, sqlcgen.DeactivateGuildParams{
		UpdatedAt: snap.UpdatedAt,
		ID:        snap.ID,
	})
	if err != nil {
		return fmt.Errorf("guild: 停用公會失敗: %w", err)
	}
	if n != 1 {
		return domain.ErrNotFound
	}
	if err := q.DeleteAllGuildMembers(ctx, snap.ID); err != nil {
		return fmt.Errorf("guild: 移除公會成員失敗: %w", err)
	}
	if err := q.DeleteAllGuildWeeklyParticipations(ctx, snap.ID); err != nil {
		return fmt.Errorf("guild: 清除公會每週配對確認失敗: %w", err)
	}
	return m.publish(ctx, tx, agg.PullEvents(), memberIDs)
}
