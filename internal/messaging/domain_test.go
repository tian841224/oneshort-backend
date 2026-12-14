// 用途：messaging 領域規則、權限 policy、游標驗證與排程工作定義的單元測試（無資料庫依賴）。

package messaging

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestNotificationType_ValidAndPreferenceFiltering(t *testing.T) {
	t.Parallel()

	allTypes := []NotificationType{
		NotifyPartyApplicationAccepted,
		NotifyPartyApplicationRejected,
		NotifyPartyApplicationAutoCancelled,
		NotifyGuildJoinRequestReviewed,
		NotifyPartyApplicationCreated,
		NotifyPartyMemberJoined,
		NotifyPartyMemberLeft,
		NotifyPartyMemberKicked,
		NotifyPartyMemberRemoved,
		NotifyPartyStatusChanged,
		NotifyPartyClosed,
		NotifyPartyIdleWarning,
	}
	require.Len(t, notificationPreferenceMap, len(allTypes))
	for _, typ := range allTypes {
		require.True(t, typ.Valid(), "類型 %s 應為合法通知類型", typ)
	}
	require.False(t, NotificationType("party.disbanded").Valid())
	require.False(t, NotificationType("guild.join_request.reviewed").Valid())
	require.False(t, NotificationType("").Valid())

	defaults := DefaultPreferences()
	require.True(t, defaults.PartyInvites)
	require.True(t, defaults.ApplicationStatus)
	require.False(t, defaults.DiscordDM)
	require.False(t, defaults.Marketing)

	cases := map[string]struct {
		prefs Preferences
		typ   NotificationType
		want  bool
	}{
		"預設開啟 application_status": {
			prefs: defaults,
			typ:   NotifyPartyApplicationAccepted,
			want:  true,
		},
		"預設開啟 guild.join_request_reviewed": {
			prefs: defaults,
			typ:   NotifyGuildJoinRequestReviewed,
			want:  true,
		},
		"預設開啟 party_invites": {
			prefs: defaults,
			typ:   NotifyPartyApplicationCreated,
			want:  true,
		},
		"關閉 application_status 後不送申請審核類通知": {
			prefs: Preferences{PartyInvites: true, ApplicationStatus: false},
			typ:   NotifyPartyApplicationRejected,
			want:  false,
		},
		"關閉 application_status 後不送公會申請結果": {
			prefs: Preferences{PartyInvites: true, ApplicationStatus: false},
			typ:   NotifyGuildJoinRequestReviewed,
			want:  false,
		},
		"關閉 application_status 不影響 party_invites": {
			prefs: Preferences{PartyInvites: true, ApplicationStatus: false},
			typ:   NotifyPartyMemberJoined,
			want:  true,
		},
		"關閉 party_invites 後不送申請與成員進出通知": {
			prefs: Preferences{PartyInvites: false, ApplicationStatus: true},
			typ:   NotifyPartyMemberLeft,
			want:  false,
		},
		"全部關閉仍送被踢通知": {
			prefs: Preferences{},
			typ:   NotifyPartyMemberKicked,
			want:  true,
		},
		"全部關閉仍送整隊編輯移出成員通知": {
			prefs: Preferences{},
			typ:   NotificationType("party.member_removed"),
			want:  true,
		},
		"全部關閉仍送隊伍狀態變更通知": {
			prefs: Preferences{},
			typ:   NotifyPartyStatusChanged,
			want:  true,
		},
		"全部關閉仍送隊伍關閉通知": {
			prefs: Preferences{},
			typ:   NotifyPartyClosed,
			want:  true,
		},
		"全部關閉仍送閒置提醒通知": {
			prefs: Preferences{},
			typ:   NotifyPartyIdleWarning,
			want:  true,
		},
		"未知類型一律回傳 false": {
			prefs: defaults,
			typ:   NotificationType("unknown.event"),
			want:  false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, isNotificationEnabled(tc.typ, tc.prefs))
		})
	}
}

func TestParseDeleteStatus(t *testing.T) {
	t.Parallel()

	s, err := ParseDeleteStatus(" read ")
	require.NoError(t, err)
	require.Equal(t, DeleteStatusRead, s)

	for _, bad := range []string{"", "unread", "all", "READ"} {
		_, err := ParseDeleteStatus(bad)
		testkit.RequireCode(t, err, ErrNotificationStatusInvalid.Code)
	}
}

func TestMarshalNotificationData(t *testing.T) {
	t.Parallel()

	b, err := marshalNotificationData(nil)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(b))

	b, err = marshalNotificationData(map[string]string{"close_reason": "IDLE_TIMEOUT"})
	require.NoError(t, err)
	require.JSONEq(t, `{"close_reason":"IDLE_TIMEOUT"}`, string(b))

	for _, bad := range []any{[]int{1, 2}, "text", 123, true} {
		_, err := marshalNotificationData(bad)
		require.Error(t, err)
	}
}

func TestNotificationCursor_Valid(t *testing.T) {
	t.Parallel()

	now := time.Unix(100, 0).UTC()
	id := uuid.Must(uuid.NewV7())
	require.True(t, NotificationCursor{CreatedAt: now, ID: id}.Valid())
	require.False(t, NotificationCursor{CreatedAt: now}.Valid())
	require.False(t, NotificationCursor{ID: id}.Valid())
	require.False(t, NotificationCursor{}.Valid())
}

func TestPolicy_AllRoles(t *testing.T) {
	t.Parallel()

	accID := uuid.Must(uuid.NewV7())
	charID := uuid.Must(uuid.NewV7())
	sessID := uuid.Must(uuid.NewV7())

	roles := map[string]struct {
		p        principal.Principal
		wantCode string
	}{
		"匿名": {
			p:        principal.Principal{},
			wantCode: apperr.CodeAccessSessionRequired,
		},
		"訪客": {
			p: principal.Principal{
				AccountID:   accID,
				Kind:        principal.KindGuest,
				CharacterID: charID,
				SessionID:   sessID,
			},
		},
		"一般會員": {
			p: principal.Principal{
				AccountID:   accID,
				Kind:        principal.KindMember,
				CharacterID: charID,
				SessionID:   sessID,
			},
		},
		"隊長或公會幹部身分的會員": {
			p: principal.Principal{
				AccountID: accID,
				Kind:      principal.KindMember,
				SessionID: sessID,
			},
		},
		"管理員": {
			p: principal.Principal{
				AccountID: accID,
				Kind:      principal.KindMember,
				IsAdmin:   true,
				SessionID: sessID,
			},
		},
	}

	for name, tc := range roles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			errAccess := canAccessOwnNotifications(tc.p)
			errPrefs := canManageNotificationPreferences(tc.p)
			if tc.wantCode != "" {
				testkit.RequireCode(t, errAccess, tc.wantCode)
				testkit.RequireCode(t, errPrefs, tc.wantCode)
				return
			}
			require.NoError(t, errAccess)
			if tc.p.IsGuest() {
				testkit.RequireCode(t, errPrefs, apperr.CodeAccessMemberRequired)
			} else {
				require.NoError(t, errPrefs)
			}
		})
	}

	for _, tc := range []struct{ role, wantCode string }{
		{"", "ACCESS_FORBIDDEN"},
		{"MEMBER", ""},
		{"OFFICER", ""},
		{"LEADER", ""},
	} {
		t.Run("公會發言/"+tc.role, func(t *testing.T) {
			err := canSendGuildChat(tc.role)
			if tc.wantCode != "" {
				testkit.RequireCode(t, err, tc.wantCode)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestJobs_NotificationRetentionSchedule(t *testing.T) {
	t.Parallel()

	m := New(Deps{
		Pool:  &db.Pool{},
		Tx:    db.NewRunner(nil, db.Hooks{}),
		Clock: clock.System{},
	})
	jobs := m.Jobs()
	_, err := scheduler.New(nil, nil, nil, nil, jobs)
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	require.Equal(t, "messaging.chat-retention", jobs[0].Name)
	require.Equal(t, 10*time.Minute, jobs[0].Every)
	require.Equal(t, "messaging.notification-retention", jobs[1].Name)
	require.Equal(t, time.Hour, jobs[1].Every)
}
