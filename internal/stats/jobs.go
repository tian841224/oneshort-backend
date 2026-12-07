// 用途：宣告 stats 模組的排程工作，由組裝根註冊到排程器並在 worker leader 上定時執行。

package stats

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// Jobs 回傳 stats 模組要註冊到排程器的所有工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{
			Name:  "stats.online-broadcast",
			Every: onlineBroadcastInterval,
			Run: func(ctx context.Context, _ time.Time) error {
				return m.BroadcastOnlineCount(ctx)
			},
		},
	}
}
