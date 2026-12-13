// 用途：在登入交易內搬移各模組的訪客資料、刪除來源帳號並組成合併摘要。

package identity

import (
	"context"
	"fmt"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func (m *Module) mergeGuest(ctx context.Context, tx db.Tx, in GuestMergeInput, operation string) (*GuestMergeResult, error) {
	in.Result = &GuestMergeResult{
		Claimed:  []GuestMergeItem{},
		Skipped:  []GuestMergeItem{},
		Warnings: []GuestMergeItem{},
	}
	if m.partyMerger != nil {
		if err := m.partyMerger.MergeGuest(ctx, tx, in); err != nil {
			return nil, fmt.Errorf("identity: 搬移訪客隊伍失敗: %w", err)
		}
	}
	// 登入時已鎖定雙方帳號。等隊伍異動完成後才加強來源列的鎖，避免通知搬移後仍有新通知寫到即將刪除的帳號。
	q := sqlcgen.New(tx)
	if _, err := q.GetAccountKindForUpdate(ctx, in.GuestAccountID); err != nil {
		return nil, fmt.Errorf("identity: 鎖定待刪除的訪客帳號失敗: %w", err)
	}
	for _, participant := range m.mergeParticipants {
		if err := participant.MergeGuest(ctx, tx, in); err != nil {
			return nil, fmt.Errorf("identity: 搬移訪客資料失敗: %w", err)
		}
	}
	deleted, err := q.DeleteGuestAccount(ctx, in.GuestAccountID)
	if err != nil {
		return nil, fmt.Errorf("%s: 刪除訪客帳號失敗: %w", operation, err)
	}
	if deleted != 1 {
		return nil, fmt.Errorf("%s: 刪除訪客帳號預期影響 1 筆，實際為 %d 筆", operation, deleted)
	}
	return in.Result, nil
}
