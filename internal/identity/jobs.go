// 用途：宣告 identity 模組的排程工作，由組裝根註冊到排程器並在 worker leader 上定時執行。

package identity

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const guestExpiryInterval = 5 * time.Minute

// Jobs 回傳 identity 模組要註冊到排程器的所有工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{
			Name:  "identity.guest-expiry",
			Every: guestExpiryInterval,
			Run: func(ctx context.Context, _ time.Time) error {
				return m.expireAndPurgeGuests(ctx)
			},
		},
	}
}
