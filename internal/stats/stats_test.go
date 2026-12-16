// 用途：stats 模組的單元測試（不需 Redis）：驗證排程工作定義、HTTP 路由設定、預設值與零值輸入防護。

package stats

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestModule_DefaultsAndNilGuards(t *testing.T) {
	clk := testkit.NewClock()
	m := New(Deps{Clock: clk})

	require.Equal(t, DefaultPresenceKey, m.presenceKey)
	require.Equal(t, DefaultPresenceLeaseTTL, m.presenceLeaseTTL)

	ctx := context.Background()
	require.NoError(t, m.Register(ctx, uuid.Nil, uuid.Nil))
	require.NoError(t, m.Renew(ctx, uuid.Nil, uuid.Nil))
	require.NoError(t, m.Unregister(ctx, uuid.Nil, uuid.Nil))
	require.Equal(t, int64(0), m.GetOnlineCount(ctx))
	require.Error(t, m.BroadcastOnlineCount(ctx))
}

func TestModule_Routes(t *testing.T) {
	m := New(Deps{Clock: testkit.NewClock()})
	routes := m.Routes()

	require.Len(t, routes, 1)
	require.Equal(t, http.MethodGet, routes[0].Method)
	require.Equal(t, "/stats/online", routes[0].Path)
	require.Equal(t, httpx.AccessPublic, routes[0].Access)
	require.NotNil(t, routes[0].Handler)

	onlineCharacters := m.OnlineCharacterRoutes()
	require.Len(t, onlineCharacters, 1)
	require.Equal(t, http.MethodGet, onlineCharacters[0].Method)
	require.Equal(t, "/stats/online-characters", onlineCharacters[0].Path)
	require.Equal(t, httpx.AccessPublic, onlineCharacters[0].Access)
	require.NotNil(t, onlineCharacters[0].Handler)
}

func TestModule_Jobs(t *testing.T) {
	m := New(Deps{Clock: testkit.NewClock()})
	jobs := m.Jobs()

	require.Len(t, jobs, 2)
	require.Equal(t, "stats.online-broadcast", jobs[0].Name)
	require.Equal(t, 10*time.Second, jobs[0].Every)
	require.Empty(t, jobs[0].Cron)
	require.False(t, jobs[0].Continuous)
	require.NotNil(t, jobs[0].Run)

	daily := jobs[1]
	require.Equal(t, "stats.daily-snapshot", daily.Name)
	require.Equal(t, "0 0 * * *", daily.Cron)
	require.Equal(t, 30, daily.CronSecond)
	require.Equal(t, gamecalendar.Location, daily.Location)
	require.NotNil(t, daily.Run)
	require.NotNil(t, daily.CatchUp)
	fire := time.Date(2026, 12, 31, 16, 0, 30, 0, time.UTC)
	require.False(t, daily.CatchUp(fire.Add(-time.Second), fire))
	require.True(t, daily.CatchUp(fire, fire))
	require.True(t, daily.CatchUp(time.Date(2027, 1, 1, 15, 59, 59, 0, time.UTC), fire))
	require.False(t, daily.CatchUp(time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC), fire))
}
