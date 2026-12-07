// 用途：宣告 messaging 模組的排程工作，由組裝根註冊到排程器並在 worker leader 上定時執行。

package messaging

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const notificationRetentionInterval = time.Hour

// Jobs 回傳 messaging 模組要註冊到排程器的所有工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{
			Name:  "messaging.chat-retention",
			Every: 10 * time.Minute,
			Run:   func(ctx context.Context, _ time.Time) error { return m.purgeExpiredLobbyMessages(ctx) },
		},
		{
			Name:  "messaging.notification-retention",
			Every: notificationRetentionInterval,
			Run: func(ctx context.Context, _ time.Time) error {
				_, err := m.PurgeExpiredNotifications(ctx)
				return err
			},
		},
	}
}
