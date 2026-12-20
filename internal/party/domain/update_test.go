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

// 客戶端送出的「現在」抵達伺服器時已稍微過去，一分鐘內都視為立即開始，開始時間取修改當下。
func TestSettingsPatchStartsNowWindow(t *testing.T) {
	in := validInput()
	in.ScheduledAt = ptr(now.Add(48 * time.Hour))
	p, err := domain.New(in)
	require.NoError(t, err)
	before := p.Snapshot()
	for _, tc := range []struct {
		name      string
		at        time.Time
		immediate bool
		invalid   bool
	}{
		{"剛好現在", now, true, false},
		{"30 秒前", now.Add(-30 * time.Second), true, false},
		{"剛好一分鐘前", now.Add(-time.Minute), true, false},
		{"61 秒前", now.Add(-61 * time.Second), false, true},
		{"未來時間", now.Add(time.Hour), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch := domain.SettingsPatch{ScheduledAt: opt.Of(tc.at)}
			require.Equal(t, tc.immediate, patch.StartsNow(now))
			changed, err := patch.Apply(before, now)
			switch {
			case tc.invalid:
				require.Contains(t, fieldsOf(t, err), "scheduled_at")
			case tc.immediate:
				require.NoError(t, err)
				require.Equal(t, domain.TimingImmediate, changed.Timing)
				require.Nil(t, changed.ScheduledAt)
				require.Equal(t, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC), changed.ActiveUntil)
			default:
				require.NoError(t, err)
				require.Equal(t, domain.TimingScheduled, changed.Timing)
				require.Equal(t, time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC), *changed.ScheduledAt)
				require.Equal(t, time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC), changed.ActiveUntil)
			}
		})
	}
}

// 這些設定只能修改、不能清空；送 null 要回報對應欄位。
func TestSettingsPatchRejectsNull(t *testing.T) {
	p, err := domain.New(validInput())
	require.NoError(t, err)
	before := p.Snapshot()
	for field, patch := range map[string]domain.SettingsPatch{
		"type":              {Type: opt.Null[domain.Type]()},
		"title":             {Title: opt.Null[string]()},
		"active_until":      {ActiveUntil: opt.Null[time.Time]()},
		"requires_password": {RequiresPassword: opt.Null[bool]()},
		"requires_approval": {RequiresApproval: opt.Null[bool]()},
		"allow_unlinked":    {AllowUnlinked: opt.Null[bool]()},
		"hidden":            {Hidden: opt.Null[bool]()},
	} {
		_, err := patch.Apply(before, now)
		require.Contains(t, fieldsOf(t, err), field, field)
	}
}

func TestSettingsPatchExistingPassword(t *testing.T) {
	for _, kind := range []domain.Kind{domain.KindStandard, domain.KindQuick} {
		t.Run(string(kind), func(t *testing.T) {
			in := validInput()
			in.Kind = kind
			in.Password = "secret"
			in.RequiresPassword = true
			p, err := domain.New(in)
			require.NoError(t, err)
			before := p.Snapshot()

			changed, err := (domain.SettingsPatch{Title: opt.Of("更新")}).Apply(before, now)
			require.NoError(t, err)
			require.Equal(t, "secret", changed.Password)
			require.True(t, changed.RequiresPassword)
			require.False(t, changed.RequiresApproval)

			_, err = (domain.SettingsPatch{RequiresApproval: opt.Of(true)}).Apply(before, now)
			require.Contains(t, fieldsOf(t, err), "requires_approval")

			_, err = (domain.SettingsPatch{
				RequiresPassword: opt.Of(false),
				Password:         opt.Of("secret"),
				RequiresApproval: opt.Of(true),
			}).Apply(before, now)
			require.Contains(t, fieldsOf(t, err), "password")

			changed, err = (domain.SettingsPatch{RequiresPassword: opt.Of(false), RequiresApproval: opt.Of(true)}).Apply(before, now)
			require.NoError(t, err)
			require.False(t, changed.RequiresPassword)
			require.Empty(t, changed.Password)
			require.True(t, changed.RequiresApproval)

			changed, err = (domain.SettingsPatch{
				RequiresPassword: opt.Of(false),
				Password:         opt.Null[string](),
				RequiresApproval: opt.Of(true),
			}).Apply(before, now)
			require.NoError(t, err)
			require.Empty(t, changed.Password)
			require.True(t, changed.RequiresApproval)

			open, err := (domain.SettingsPatch{RequiresPassword: opt.Of(false)}).Apply(before, now)
			require.NoError(t, err)
			require.False(t, open.RequiresPassword)
			require.Empty(t, open.Password)
			require.False(t, open.RequiresApproval)
		})
	}
}

func TestSettingsPatchJoinModeTransitions(t *testing.T) {
	for _, kind := range []domain.Kind{domain.KindStandard, domain.KindQuick} {
		t.Run(string(kind), func(t *testing.T) {
			// 審核房切密碼房：未明確關閉審核時拒絕，同時關閉審核與設定密碼則一次切換。
			approvalIn := validInput()
			approvalIn.Kind = kind
			approvalIn.RequiresApproval = true
			approvalParty, err := domain.New(approvalIn)
			require.NoError(t, err)
			approvalSnap := approvalParty.Snapshot()

			_, err = (domain.SettingsPatch{RequiresPassword: opt.Of(true), Password: opt.Of("pass1")}).Apply(approvalSnap, now)
			require.Contains(t, fieldsOf(t, err), "requires_approval")

			toPassword, err := (domain.SettingsPatch{
				RequiresApproval: opt.Of(false),
				RequiresPassword: opt.Of(true),
				Password:         opt.Of("pass1"),
			}).Apply(approvalSnap, now)
			require.NoError(t, err)
			require.False(t, toPassword.RequiresApproval)
			require.True(t, toPassword.RequiresPassword)
			require.Equal(t, "pass1", toPassword.Password)

			toOpen, err := (domain.SettingsPatch{RequiresApproval: opt.Of(false)}).Apply(approvalSnap, now)
			require.NoError(t, err)
			require.False(t, toOpen.RequiresApproval)
			require.False(t, toOpen.RequiresPassword)
			require.Empty(t, toOpen.Password)

			// 開放房不能同時開密碼與審核。
			_, err = (domain.SettingsPatch{
				RequiresPassword: opt.Of(true),
				Password:         opt.Of("pass2"),
				RequiresApproval: opt.Of(true),
			}).Apply(toOpen, now)
			require.Contains(t, fieldsOf(t, err), "requires_approval")
		})
	}
}
