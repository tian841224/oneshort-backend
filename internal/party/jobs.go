// 用途：宣告 party 模組的排程工作，由組裝根註冊到排程器並在 worker leader 上定時執行。

package party

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// Jobs 回傳 party 模組要註冊到排程器的所有工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{
			Name:  "party.lifecycle-sweep",
			Every: time.Minute,
			Run:   m.sweepLifecycle,
		},
		{
			Name:  "party.password-grant-retention",
			Every: time.Hour,
			Run: func(ctx context.Context, now time.Time) error {
				_, err := m.PurgeExpiredPasswordGrants(ctx, now)
				return err
			},
		},
	}
}
