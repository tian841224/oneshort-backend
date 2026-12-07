// 用途：在登入交易內協調各模組搬移訪客資料。

package identity

import (
	"context"
	"fmt"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func (m *Module) mergeGuest(ctx context.Context, tx db.Tx, in GuestMergeInput) error {
	for _, participant := range m.mergeParticipants {
		if err := participant.MergeGuest(ctx, tx, in); err != nil {
			return fmt.Errorf("identity: 搬移訪客資料失敗: %w", err)
		}
	}
	return nil
}
