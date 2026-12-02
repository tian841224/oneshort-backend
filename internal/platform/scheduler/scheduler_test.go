package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

func taipei(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Taipei")
	require.NoError(t, err)
	return loc
}

func TestNextFire_UsesJobLocation(t *testing.T) {
	cs, err := scheduler.ParseCron("0 8 * * 4") // Thursday 08:00
	require.NoError(t, err)
	// Wednesday 2026-12-02 12:00 UTC = Wednesday 20:00 Taipei
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	next := scheduler.NextFire(cs, taipei(t), now)

	require.Equal(t, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), next) // Thu 08:00 Taipei
}

func TestPrevFire_FindsLatestFiringBeforeNow(t *testing.T) {
	cs, err := scheduler.ParseCron("30 0 * * *") // daily 00:30
	require.NoError(t, err)
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC) // 09:00 Taipei

	prev, ok := scheduler.PrevFire(cs, taipei(t), now)

	require.True(t, ok)
	require.Equal(t, time.Date(2026, 12, 1, 16, 30, 0, 0, time.UTC), prev) // 00:30 Taipei same day
}

func TestNew_RejectsInvalidJobs(t *testing.T) {
	run := func(context.Context, time.Time) error { return nil }
	cases := map[string]scheduler.Job{
		"bad name":          {Name: "Party_Sweep", Every: time.Minute, Run: run},
		"both schedules":    {Name: "party.sweep", Every: time.Minute, Cron: "* * * * *", Location: time.UTC, Run: run},
		"no schedule":       {Name: "party.sweep", Run: run},
		"cron without zone": {Name: "party.sweep", Cron: "* * * * *", Run: run},
		"bad cron":          {Name: "party.sweep", Cron: "every day", Location: time.UTC, Run: run},
		"no run":            {Name: "party.sweep", Every: time.Minute},
	}
	for name, job := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := scheduler.New(nil, nil, nil, nil, []scheduler.Job{job})
			require.Error(t, err)
		})
	}
}

func TestNew_RejectsDuplicateNames(t *testing.T) {
	run := func(context.Context, time.Time) error { return nil }
	j := scheduler.Job{Name: "party.sweep", Every: time.Minute, Run: run}

	_, err := scheduler.New(nil, nil, nil, nil, []scheduler.Job{j, j})

	require.ErrorContains(t, err, "duplicate")
}

func TestPartial_IsDetectable(t *testing.T) {
	cause := errors.New("item 3")

	err := scheduler.Partial(cause)

	require.ErrorIs(t, err, scheduler.ErrPartial)
	require.ErrorIs(t, err, cause)
}
