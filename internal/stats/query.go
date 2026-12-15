// 用途：在每個 API 程序快取一筆公開會員總數，管理端的即時統計不共用這筆快取。

package stats

import (
	"context"
	"sync"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

type summaryCache struct {
	mu      sync.Mutex
	users   int64
	expires time.Time
}

func (m *Module) totalUsers(ctx context.Context) (int64, error) {
	if m.identity == nil || m.pool == nil {
		return 0, apperr.ErrInternal
	}
	// 同一時間只讓一個請求重新計算，查詢失敗時不延長快取。
	m.summary.mu.Lock()
	defer m.summary.mu.Unlock()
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
