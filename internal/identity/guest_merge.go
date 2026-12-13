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
	for _, participant := range m.mergeParticipants {
		if err := participant.MergeGuest(ctx, tx, in); err != nil {
			return nil, fmt.Errorf("identity: 搬移訪客資料失敗: %w", err)
		}
	}
	deleted, err := sqlcgen.New(tx).DeleteGuestAccount(ctx, in.GuestAccountID)
	if err != nil {
		return nil, fmt.Errorf("%s: 刪除訪客帳號失敗: %w", operation, err)
	}
	if deleted != 1 {
		return nil, fmt.Errorf("%s: 刪除訪客帳號預期影響 1 筆，實際為 %d 筆", operation, deleted)
	}
	return in.Result, nil
}
