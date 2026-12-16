// 用途：檢查會員帳號的合併條件，並收回來源帳號的隊伍授權。

package party

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// ListMergeBlockers 在呼叫端已鎖定雙方帳號和角色後，按帳號回報阻擋原因，不揭露隊伍資訊。
func (*Module) ListMergeBlockers(ctx context.Context, q db.Querier, sourceID, targetID uuid.UUID) ([]identity.MergeBlocker, error) {
	rows, err := sqlcgen.New(q).ListAccountMergeBlockers(ctx, sqlcgen.ListAccountMergeBlockersParams{
		SourceID: sourceID, TargetID: targetID,
	})
	if err != nil {
		return nil, fmt.Errorf("party.ListMergeBlockers: 查詢隊伍狀態失敗: %w", err)
	}
	var blockers []identity.MergeBlocker
	for _, row := range rows {
		prefix, account := "TARGET_", "目前帳號"
		if row.AccountID == sourceID {
			prefix, account = "SOURCE_", "這個 Discord 所屬帳號"
		}
		if row.IsMember {
			blockers = append(blockers, identity.MergeBlocker{
				Code: prefix + "PARTY_MEMBER", Message: account + "仍在隊伍中，請先離隊或解散隊伍",
			})
		}
		if row.HasPending {
			blockers = append(blockers, identity.MergeBlocker{
				Code: prefix + "PARTY_APPLICATION_PENDING", Message: account + "仍有待審的隊伍申請，請先取消申請",
			})
		}
	}
	return blockers, nil
}

// MergeAccounts 在雙方帳號與角色已鎖定、角色尚未搬移時，撤銷來源帳號的看房、檢視與訂閱資格。
func (m *Module) MergeAccounts(ctx context.Context, tx db.Tx, sourceID, targetID uuid.UUID) error {
	if tx == nil || sourceID == uuid.Nil || targetID == uuid.Nil || sourceID == targetID {
		return domain.ErrInvalid
	}
	q := sqlcgen.New(tx)
	ids, err := q.LockAccountMergeParties(ctx, sqlcgen.LockAccountMergePartiesParams{
		SourceID: sourceID, TargetID: targetID,
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	// 其他隊長可在等鎖期間重新公開預約隊伍，必須回滾已執行的合併操作。
	blockers, err := m.ListMergeBlockers(ctx, tx, sourceID, targetID)
	if err != nil {
		return err
	}
	if len(blockers) != 0 {
		return ErrConcurrentChange
	}

	rosters, err := departureRosters(ctx, q, ids, sourceID, principal.KindMember)
	if err != nil {
		return err
	}
	if err := q.DeleteAccountPartyGrants(ctx, sqlcgen.DeleteAccountPartyGrantsParams{PartyIds: ids, AccountID: sourceID}); err != nil {
		return err
	}
	evs, err := clearAccountVisits(ctx, q, ids, sourceID, principal.KindMember)
	if err != nil {
		return err
	}
	// 隱藏預約隊伍的席位跟著角色保留，來源帳號同時失去隊伍狀態與隊聊訂閱。
	for _, id := range ids {
		if len(rosters[id]) > 0 {
			evs = append(evs, realtime.RevokeSubscriptions(sourceID, realtime.SubscriptionRevoked{
				Rooms: []string{realtime.PartyRoom(id), realtime.PartyChatRoom(id)},
			}))
		}
	}
	return m.outbox.Enqueue(ctx, tx, evs...)
}
