// 用途：排程器的單元測試（不需要資料庫），驗證 cron 時區計算、找上一次觸發、工作設定檢查與 Partial 錯誤。

package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// taipei 回傳台北時區。
func taipei(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Taipei")
	require.NoError(t, err)
	return loc
}

func TestNextFire_UsesJobLocation(t *testing.T) {
	cs, err := scheduler.ParseCron("0 8 * * 4") // 每週四 08:00
	require.NoError(t, err)
	// 2026-12-02（週三）12:00 UTC = 台北時間週三 20:00
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	next := scheduler.NextFire(cs, taipei(t), now)

	require.Equal(t, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), next) // 台北時間週四 08:00
}

func TestPrevFire_FindsLatestFiringBeforeNow(t *testing.T) {
	cs, err := scheduler.ParseCron("30 0 * * *") // 每天 00:30
	require.NoError(t, err)
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC) // 台北時間 09:00

	prev, ok := scheduler.PrevFire(cs, taipei(t), now)

	require.True(t, ok)
	require.Equal(t, time.Date(2026, 12, 1, 16, 30, 0, 0, time.UTC), prev) // 台北時間同一天 00:30
}

func TestNew_RejectsInvalidJobs(t *testing.T) {
	run := func(context.Context, time.Time) error { return nil }
	cases := map[string]scheduler.Job{
		"bad name":                 {Name: "Party_Sweep", Every: time.Minute, Run: run},
		"both schedules":           {Name: "party.sweep", Every: time.Minute, Cron: "* * * * *", Location: time.UTC, Run: run},
		"continuous with every":    {Name: "platform.outbox-dispatch", Continuous: true, Every: time.Second, Run: run},
		"continuous with cron":     {Name: "platform.outbox-dispatch", Continuous: true, Cron: "* * * * *", Location: time.UTC, Run: run},
		"continuous with location": {Name: "platform.outbox-dispatch", Continuous: true, Location: time.UTC, Run: run},
		"continuous with catchup":  {Name: "platform.outbox-dispatch", Continuous: true, CatchUp: func(time.Time, time.Time) bool { return true }, Run: run},
		"no schedule":              {Name: "party.sweep", Run: run},
		"cron without zone":        {Name: "party.sweep", Cron: "* * * * *", Run: run},
		"negative second":          {Name: "test.daily", Cron: "0 0 * * *", CronSecond: -1, Location: time.UTC, Run: run},
		"second beyond minute":     {Name: "test.daily", Cron: "0 0 * * *", CronSecond: 60, Location: time.UTC, Run: run},
		"second with every":        {Name: "test.tick", Every: time.Minute, CronSecond: 30, Run: run},
		"second with continuous":   {Name: "test.dispatch", Continuous: true, CronSecond: 30, Run: run},
		"six field cron":           {Name: "test.daily", Cron: "30 0 0 * * *", Location: time.UTC, Run: run},
		"bad cron":                 {Name: "party.sweep", Cron: "every day", Location: time.UTC, Run: run},
		"no run":                   {Name: "party.sweep", Every: time.Minute},
	}
	for name, job := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := scheduler.New(nil, nil, nil, nil, []scheduler.Job{job})
			require.Error(t, err)
		})
	}
}

func TestNew_AcceptsLastSecondOfMinute(t *testing.T) {
	_, err := scheduler.New(nil, nil, nil, nil, []scheduler.Job{{
		Name: "test.daily", Cron: "0 0 * * *", CronSecond: 59, Location: taipei(t),
		Run: func(context.Context, time.Time) error { return nil },
	}})
	require.NoError(t, err)
}

func TestNew_AcceptsContinuousJob(t *testing.T) {
	run := func(context.Context, time.Time) error { return nil }
	_, err := scheduler.New(nil, nil, nil, nil, []scheduler.Job{
		{Name: "platform.outbox-dispatch", Continuous: true, Run: run},
	})
	require.NoError(t, err)
}

func TestNew_RejectsDuplicateNames(t *testing.T) {
	run := func(context.Context, time.Time) error { return nil }
	j := scheduler.Job{Name: "party.sweep", Every: time.Minute, Run: run}

	_, err := scheduler.New(nil, nil, nil, nil, []scheduler.Job{j, j})

	require.ErrorContains(t, err, "重複")
}

func TestPartial_IsDetectable(t *testing.T) {
	cause := errors.New("item 3")

	err := scheduler.Partial(cause)

	require.ErrorIs(t, err, scheduler.ErrPartial)
	require.ErrorIs(t, err, cause)
}
