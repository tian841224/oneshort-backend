// 用途：確認關團通知按關閉原因、隊伍種類與隊長身分決定收件者。

package domain_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestPolicy_NotifyOnClose(t *testing.T) {
	for _, tc := range []struct {
		name           string
		kind           domain.Kind
		reason         domain.CloseReason
		leader, member bool
	}{
		{"主動解散不通知本人", domain.KindStandard, domain.CloseByLeader, false, true},
		{"房主解散仍要通知其他成員", domain.KindQuick, domain.CloseByLeader, false, true},
		{"一般隊伍閒置通知全隊", domain.KindStandard, domain.CloseIdleTimeout, true, true},
		{"快速隊伍閒置只通知房主", domain.KindQuick, domain.CloseIdleTimeout, true, false},
		{"訪客隊長過期只通知其他成員", domain.KindStandard, domain.CloseLeaderExpired, false, true},
		{"快速隊伍找不到房主", domain.KindQuick, domain.CloseLeaderExpired, false, true},
		{"無人接任仍通知受影響成員", domain.KindStandard, domain.CloseEmpty, false, true},
		{"管理員強制關閉一般隊伍", domain.KindStandard, "ADMIN", true, true},
		{"管理員強制關閉快速隊伍", domain.KindQuick, "ADMIN", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := domain.Policy{Kind: tc.kind, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
			require.Equal(t, tc.leader, p.NotifyOnClose(tc.reason, true, tc.reason == domain.CloseByLeader), "隊長")
			require.Equal(t, tc.member, p.NotifyOnClose(tc.reason, false, false), "其他成員")
			if tc.reason == domain.CloseLeaderExpired {
				require.False(t, p.NotifyOnClose(tc.reason, false, true), "未占隊長席的離隊訪客")
			}
		})
	}
}

func TestPolicy_NotifyOnGuildClose(t *testing.T) {
	p := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild}
	require.True(t, p.NotifyOnClose(domain.CloseByLeader, true, false))
	require.False(t, p.NotifyOnClose(domain.CloseByLeader, false, true))
	require.True(t, p.NotifyOnClose(domain.CloseGuildDisbanded, true, false))
	require.True(t, p.NotifyOnClose(domain.CloseGuildDisbanded, false, false))
	require.True(t, p.NotifyOnClose("ADMIN", true, true), "在隊管理員兼任隊長")
	require.True(t, p.NotifyOnClose("ADMIN", false, true), "在隊管理員為一般成員")
}
