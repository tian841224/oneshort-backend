// 用途：冪等紀錄的排程工作 platform.idempotency-retention（每小時清除超過 24 小時的紀錄）。

package idempotency

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// JobRetention 是冪等紀錄保留清除工作名稱。
const JobRetention = "platform.idempotency-retention"

// Jobs 回傳需要註冊到排程器的工作清單。
func (s *Store) Jobs() []scheduler.Job {
	return []scheduler.Job{{
		Name:  JobRetention,
		Every: time.Hour,
		Run: func(ctx context.Context, _ time.Time) error {
			_, err := s.PurgeExpired(ctx)
			return err
		},
	}}
}
