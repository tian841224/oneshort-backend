// 用途：在示範帳號交易內建立一次歡迎公告，保留管理員後續的修改、停用及刪除。

package moderation

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
)

// DemoAnnouncement 只負責示範公告的首次建立。
type DemoAnnouncement struct {
	now    time.Time
	writer *outbox.Writer
}

// PrepareDemoAnnouncement 為示範公告準備建立時間及事件寫入器。
func PrepareDemoAnnouncement(clk clock.Clock) *DemoAnnouncement {
	return &DemoAnnouncement{now: clk.Now().UTC(), writer: outbox.NewWriter(clk)}
}

// SeedDemoAnnouncement 使用呼叫端已鎖定並核對身分的管理員帳號。
func (d *DemoAnnouncement) SeedDemoAnnouncement(ctx context.Context, tx db.Tx, adminID uuid.UUID) (int64, error) {
	q := sqlcgen.New(tx)
	if err := q.LockAnnouncements(ctx); err != nil {
		return 0, fmt.Errorf("moderation: 鎖定公告失敗: %w", err)
	}
	// 公告刪除後仍保留首次建立紀錄，避免重跑時復原。
	n, err := q.InsertDemoAnnouncementSeed(ctx)
	if err != nil {
		return 0, fmt.Errorf("moderation: 寫入示範公告建立紀錄失敗: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	if _, err := q.InsertAnnouncement(ctx, sqlcgen.InsertAnnouncementParams{
		ID:        uuid.MustParse("01900000-0000-7000-8000-000000000401"),
		Content:   "歡迎來到 OneShort！你可以加入示範隊伍，或建立自己的隊伍招募夥伴。",
		Active:    true,
		CreatedBy: &adminID,
		CreatedAt: d.now,
	}); err != nil {
		return 0, fmt.Errorf("moderation: 寫入示範公告失敗: %w", err)
	}
	if err := broadcastAnnouncements(ctx, tx, d.writer); err != nil {
		return 0, err
	}
	return 1, nil
}
