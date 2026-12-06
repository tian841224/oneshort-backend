// 用途：宣告 identity 模組的排程工作，由組裝根註冊到排程器並在 worker leader 上定時執行。

package identity

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const (
	guestExpiryInterval     = 5 * time.Minute
	guestPurgeInterval      = time.Hour
	authCleanupInterval     = time.Hour
	sessionPurgeCron        = "0 4 * * *"
	sessionPurgeCatchUpSpan = 24 * time.Hour
)

// Jobs 回傳 identity 模組要註冊到排程器的所有工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{
			Name:  "identity.guest-expiry",
			Every: guestExpiryInterval,
			Run: func(ctx context.Context, _ time.Time) error {
				_, err := m.ExpireInactiveGuests(ctx)
				return err
			},
		},
		{
			Name:  "identity.guest-purge",
			Every: guestPurgeInterval,
			Run: func(ctx context.Context, _ time.Time) error {
				_, err := m.PurgeExpiredGuests(ctx)
				return err
			},
		},
		{
			Name:     "identity.session-purge",
			Cron:     sessionPurgeCron,
			Location: gamecalendar.Location,
			CatchUp: func(now, missed time.Time) bool {
				return now.Sub(missed) < sessionPurgeCatchUpSpan
			},
			Run: func(ctx context.Context, _ time.Time) error {
				_, err := m.PurgeInactiveSessions(ctx)
				return err
			},
		},
		{
			Name:  "identity.auth-cleanup",
			Every: authCleanupInterval,
			Run: func(ctx context.Context, _ time.Time) error {
				_, err := m.CleanupExpiredMergeIntents(ctx)
				return err
			},
		},
	}
}
