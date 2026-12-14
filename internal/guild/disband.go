// 用途：會長解散公會的寫入用例：停用公會、移除所有成員、送出解散通知與撤銷即時房間訂閱。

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
		q := sqlcgen.New(tx)
		members, err := q.ListGuildMembersForUpdate(ctx, guildID)
		if err != nil {
			return fmt.Errorf("guild.DisbandGuild: 鎖定公會成員失敗: %w", err)
		}
		var callerRole domain.Role
		memberIDs := make([]uuid.UUID, len(members))
		for i, mbr := range members {
			memberIDs[i] = mbr.AccountID
			if mbr.AccountID == fresh.AccountID {
				callerRole = domain.Role(mbr.Role)
			}
		}
		if err := domain.CanDisband(actorOf(fresh), row.IsActive, callerRole); err != nil {
			return err
		}

		agg := rehydrateGuild(row)
		if err := agg.Disband(m.clock.Now()); err != nil {
			return err
		}
		return m.saveDisband(ctx, tx, agg, memberIDs)
	})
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
