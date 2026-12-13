// 用途：由隊伍成員資格及待審申請判斷會員帳號能否合併。

package party

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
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
