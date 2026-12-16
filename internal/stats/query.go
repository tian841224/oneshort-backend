// 用途：在每個 API 程序快取一筆公開會員總數，管理端的即時統計不共用這筆快取。

package stats

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

type summaryCache struct {
	gate    chan struct{}
	users   int64
	expires time.Time
}

func (m *Module) totalUsers(ctx context.Context) (int64, error) {
	if m.identity == nil || m.pool == nil {
		return 0, apperr.ErrInternal
	}
	// 只讓一個請求更新快取，等待期間可隨請求取消而離開。
	select {
	case m.summary.gate <- struct{}{}:
		defer func() { <-m.summary.gate }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	now := m.clock.Now()
	if now.Before(m.summary.expires) {
		return m.summary.users, nil
	}
	users, err := m.identity.CountMembers(ctx, m.pool)
	if err != nil {
		return 0, err
	}
	m.summary.users = users
	m.summary.expires = now.Add(time.Minute)
	return users, nil
}
