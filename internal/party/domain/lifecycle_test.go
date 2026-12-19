// 用途：驗證活動後的公開狀態，以及閒置提醒與關閉的時間邊界。

package domain_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestActivityVisibility(t *testing.T) {
	manual, idle := "MANUAL", "IDLE"
	show, hide := false, true
	for _, tc := range []struct {
		name     string
		status   domain.Status
		reason   *string
		hidden   *bool
		want     domain.Status
		conflict bool
	}{
		{"公開可以隱藏", domain.StatusActive, nil, &hide, domain.StatusHidden, false},
		{"公開不接受重複公開", domain.StatusRecruiting, nil, &show, "", true},
		{"手動隱藏可取消", domain.StatusHidden, &manual, &show, domain.StatusRecruiting, false},
		{"手動隱藏不受活動影響", domain.StatusHidden, &manual, nil, domain.StatusHidden, false},
		{"自動隱藏後有活動", domain.StatusHidden, &idle, nil, domain.StatusRecruiting, false},
		{"隊長可以取消自動隱藏", domain.StatusHidden, &idle, &show, domain.StatusRecruiting, false},
		{"不能直接轉手動隱藏", domain.StatusHidden, &idle, &hide, "", true},
		{"手動隱藏不接受重複操作", domain.StatusHidden, &manual, &hide, "", true},
		{"關團後不可恢復", domain.StatusClosed, nil, &show, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			visibility, err := domain.AfterActivity(tc.status, tc.reason, tc.hidden, 3, 2)
			if tc.conflict {
				require.ErrorIs(t, err, domain.ErrVisibilityConflict)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, visibility.Status)
			if tc.want == domain.StatusHidden {
				require.Equal(t, &manual, visibility.HiddenReason)
			} else {
				require.Nil(t, visibility.HiddenReason)
			}
		})
	}
	full, err := domain.AfterActivity(domain.StatusHidden, &idle, nil, 3, 3)
	require.NoError(t, err)
	require.Equal(t, domain.StatusActive, full.Status)
}

func TestIdleProgress(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := start.Add(d); return &v }
	const min = time.Minute
	for _, tc := range []struct {
		name            string
		now, updated    time.Duration
		stage           string
		scheduled, chat *time.Time
		want            domain.IdleAction
	}{
		{"時限前", 60*min - time.Nanosecond, 0, "", nil, nil, domain.IdleKeep},
		{"第一次", 60 * min, 0, "", nil, nil, domain.IdleWarn},
		{"預約起算", 110 * min, 0, "", at(51 * min), nil, domain.IdleKeep},
		{"預約後又有聊天", 120 * min, 0, "", at(45 * min), at(61 * min), domain.IdleRecordChat},
		{"已提醒不重送", 115*min - time.Nanosecond, 60 * min, "WARNED", nil, nil, domain.IdleKeep},
		{"補最後提醒", 115 * min, 0, "", nil, nil, domain.IdleWarnFinal},
		{"第一次延誤仍按總時間", 115 * min, 75 * min, "WARNED", nil, nil, domain.IdleWarnFinal},
		{"逾時缺最後提醒", 180 * min, 60 * min, "WARNED", nil, nil, domain.IdleWarnFinal},
		{"最後提醒延誤留足五分鐘", 130*min - time.Nanosecond, 125 * min, "FINAL_WARNED", nil, nil, domain.IdleKeep},
		{"滿五分鐘", 130 * min, 125 * min, "FINAL_WARNED", nil, nil, domain.IdleClose},
		{"已提醒後新訊息", 120 * min, 115 * min, "FINAL_WARNED", nil, at(119 * min), domain.IdleRestore},
		{"新訊息後又過一小時", 179 * min, 115 * min, "FINAL_WARNED", nil, at(119 * min), domain.IdleWarn},
		{"新訊息後再次超過兩小時", 250 * min, 115 * min, "FINAL_WARNED", nil, at(119 * min), domain.IdleWarnFinal},
		{"舊訊息不重算", 120 * min, 115 * min, "FINAL_WARNED", nil, at(-min), domain.IdleClose},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := domain.IdleState{Activity: start, UpdatedAt: *at(tc.updated), Stage: domain.IdleStage(tc.stage), ScheduledAt: tc.scheduled}
			action, activity := state.Next(*at(tc.now), tc.chat)
			require.Equal(t, tc.want, action)
			if tc.chat != nil && tc.chat.After(start) {
				require.Equal(t, *tc.chat, activity)
			} else {
				require.Equal(t, start, activity)
			}
		})
	}
}
