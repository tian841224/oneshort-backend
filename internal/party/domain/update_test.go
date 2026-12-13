// 用途：檢查部分更新的空值、開始時間與加入設定。
package domain_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestSettingsPatchTime(t *testing.T) {
	in := validInput()
	in.ScheduledAt = ptr(now.Add(48 * time.Hour))
	p, err := domain.New(in)
	require.NoError(t, err)
	before := p.Snapshot()
	for _, at := range []opt.Optional[time.Time]{opt.Null[time.Time](), opt.Of(now)} {
		changed, err := (domain.SettingsPatch{ScheduledAt: at}).Apply(before, now)
		require.NoError(t, err)
		require.Nil(t, changed.ScheduledAt)
		require.Equal(t, domain.TimingImmediate, changed.Timing)
		require.Equal(t, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC), changed.ActiveUntil)
		_, err = (domain.SettingsPatch{ScheduledAt: opt.Of(*before.ScheduledAt)}).Apply(changed, now)
		require.Contains(t, fieldsOf(t, err), "scheduled_at")
	}
	_, err = (domain.SettingsPatch{ActiveUntil: opt.Of(now)}).Apply(before, now)
	require.Contains(t, fieldsOf(t, err), "active_until")
}

func TestSettingsPatchExistingPassword(t *testing.T) {
	in := validInput()
	in.Kind = domain.KindQuick
	in.Password = "secret"
	in.RequiresPassword = true
	p, err := domain.New(in)
	require.NoError(t, err)
	before := p.Snapshot()
	changed, err := (domain.SettingsPatch{Title: opt.Of("更新")}).Apply(before, now)
	require.NoError(t, err)
	require.Equal(t, "secret", changed.Password)
	_, err = (domain.SettingsPatch{RequiresApproval: opt.Of(true)}).Apply(before, now)
	require.Contains(t, fieldsOf(t, err), "requires_approval")
	changed, err = (domain.SettingsPatch{RequiresPassword: opt.Of(false), RequiresApproval: opt.Of(true)}).Apply(before, now)
	require.NoError(t, err)
	require.Empty(t, changed.Password)
}
