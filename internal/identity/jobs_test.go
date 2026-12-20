// 用途：identity 排程工作的單元測試，驗證工作名稱、排程類型、遊戲時區設定與補跑視窗邊界。

package identity_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

func TestJobs_ConfigurationAndSessionPurgeSchedule(t *testing.T) {
	m := identity.New(identity.Deps{
		Clock:     clock.System{},
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		PINPepper: "test-pepper",
	})

	jobs := m.Jobs()
	_, err := scheduler.New(nil, nil, nil, nil, jobs)
	require.NoError(t, err)

	byName := make(map[string]scheduler.Job, len(jobs))
	for _, j := range jobs {
		byName[j.Name] = j
	}
	require.Len(t, byName, 4)

	require.Equal(t, 5*time.Minute, byName["identity.guest-expiry"].Every)
	require.Equal(t, time.Hour, byName["identity.guest-purge"].Every)

	purge := byName["identity.session-purge"]
	require.Zero(t, purge.Every)
	require.Equal(t, "0 4 * * *", purge.Cron)
	require.Equal(t, gamecalendar.Location, purge.Location)
	require.NotNil(t, purge.CatchUp)

	cs, err := scheduler.ParseCron(purge.Cron)
	require.NoError(t, err)
	// 2026-12-06 19:59 UTC 等於台北時間 2026-12-07 03:59。
	now := time.Date(2026, 12, 6, 19, 59, 0, 0, time.UTC)
	next := scheduler.NextFire(cs, purge.Location, now)
	require.Equal(t, time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC), next)

	missed := time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)
	require.True(t, purge.CatchUp(missed.Add(23*time.Hour+59*time.Minute), missed))
	require.False(t, purge.CatchUp(missed.Add(24*time.Hour), missed))

	bans := byName["identity.ban-retention"]
	require.Zero(t, bans.Every)
	require.Equal(t, "15 5 * * *", bans.Cron)
	require.Equal(t, gamecalendar.Location, bans.Location)
	require.True(t, bans.CatchUp(missed.Add(24*time.Hour), missed))
	require.False(t, bans.CatchUp(missed.Add(24*time.Hour+time.Second), missed))
}
