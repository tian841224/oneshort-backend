// 用途：隊伍通知的共同出口，寫入前補上隊伍名稱。

package party

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// notify 補上隊伍名稱後寫入通知。呼叫端必須已鎖定通知提到的隊伍，讀到的才是事件發生當下的名稱。
// 同一次操作也改了名稱時，呼叫端要先填好改名前的名稱，這裡不覆寫。
// 隊伍名稱受 parties_title_ck 限制為 1–64 字，空字串只代表呼叫端沒有填。
// 只有 UpdateParty 會改名：它在寫入新名稱前發出的通知讀到的仍是原名稱，寫入後的通知由它填好原名稱。
func (m *Module) notify(ctx context.Context, tx db.Tx, notes []messaging.Notification) error {
	unnamed := map[uuid.UUID][]*messaging.PartyRef{}
	var ids []uuid.UUID
	for _, note := range notes {
		data, ok := note.Data.(interface{ Ref() *messaging.PartyRef })
		if !ok {
			return fmt.Errorf("party: 通知 %s 的資料 %T 沒有隊伍欄位", note.Type, note.Data)
		}
		ref := data.Ref()
		if ref.PartyTitle != "" {
			continue
		}
		if _, seen := unnamed[ref.PartyID]; !seen {
			ids = append(ids, ref.PartyID)
		}
		unnamed[ref.PartyID] = append(unnamed[ref.PartyID], ref)
	}
	if len(ids) > 0 {
		rows, err := sqlcgen.New(tx).ListPartyTitles(ctx, ids)
		if err != nil {
			return fmt.Errorf("party: 查詢通知的隊伍名稱失敗: %w", err)
		}
		if len(rows) != len(ids) {
			return fmt.Errorf("party: 通知提到的隊伍有 %d 支，只查到 %d 支", len(ids), len(rows))
		}
		for _, row := range rows {
			for _, ref := range unnamed[row.ID] {
				ref.PartyTitle = row.Title
			}
		}
	}
	return m.messaging.Notify(ctx, tx, notes)
}
