// 用途：PartyPolicy 的表格測試。預期值直接抄自規則矩陣，不用正式程式碼的算法算出來。

package domain_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestPolicy_Matrix(t *testing.T) {
	type row struct {
		name            string
		policy          domain.Policy
		guestsMayCreate bool
		slotConditions  bool
		exclusive       bool
		inPublicList    bool
	}
	rows := []row{
		{"一般公開即時", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}, true, true, true, true},
		{"一般公開預約", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingScheduled}, false, true, false, true},
		{"公會即時", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}, false, true, true, false},
		{"公會預約", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}, false, true, false, false},
		{"快速", domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}, true, false, true, true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			require.True(t, r.policy.Supported())
			require.Equal(t, r.guestsMayCreate, r.policy.GuestsMayParticipate(), "開放訪客參與、訪客可建立")
			require.Equal(t, r.slotConditions, r.policy.SlotConditionsAllowed(), "席位可設職業、等級、必填")
			require.Equal(t, r.exclusive, r.policy.Exclusive(), "加入佔用活動排他")
			require.Equal(t, r.inPublicList, r.policy.InPublicList(), "出現在公開列表")
		})
	}
}

func TestPolicy_QuickGuildUnsupported(t *testing.T) {
	p := domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}
	require.False(t, p.Supported())
}

func TestPolicy_CanChat(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       domain.Status
		member, want bool
	}{
		{"匿名或未入隊", domain.StatusRecruiting, false, false},
		{"訪客隊長", domain.StatusRecruiting, true, true},
		{"已滿員的會員", domain.StatusActive, true, true},
		{"隱藏房隊員", domain.StatusHidden, true, true},
		{"待審或看房", domain.StatusActive, false, false},
		{"只有管理資格", domain.StatusHidden, false, false},
		{"已關團", domain.StatusClosed, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []domain.Kind{domain.KindStandard, domain.KindQuick} {
				policy := domain.Policy{Kind: kind, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
				require.Equal(t, tc.want, policy.CanChat(tc.status, tc.member))
				policy.Scope = domain.ScopeGuild
				require.Equal(t, kind == domain.KindStandard && tc.want, policy.CanChat(tc.status, tc.member))
			}
		})
	}
}

func TestPolicy_SchedulingAllowed(t *testing.T) {
	require.True(t, domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic}.SchedulingAllowed())
	require.True(t, domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild}.SchedulingAllowed())
	require.False(t, domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic}.SchedulingAllowed(), "快速隊伍不能預約")
}

func TestPolicy_VisitorChatAllowed(t *testing.T) {
	for _, kind := range []domain.Kind{domain.KindQuick, domain.KindStandard} {
		open := domain.Policy{Kind: kind, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
		require.True(t, open.VisitorChatAllowed(false), kind)
		require.False(t, open.VisitorChatAllowed(true), "審核房只給在隊者")
		guild := domain.Policy{Kind: kind, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}
		require.False(t, guild.VisitorChatAllowed(false), "公會範圍只給在隊者")
	}
}

func TestPolicy_VisitorsAllowed(t *testing.T) {
	require.True(t, domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}.VisitorsAllowed())
	require.False(t, domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}.VisitorsAllowed())
	require.True(t, domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}.VisitorsAllowed())
	require.False(t, domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}.VisitorsAllowed())
}

func TestPolicy_ApplicantIdentity(t *testing.T) {
	room := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	guest := domain.ApplicantIdentity{Guest: true}
	member := domain.ApplicantIdentity{}
	linked := domain.ApplicantIdentity{DiscordLinked: true}
	require.NoError(t, room.CheckApplicant(guest, true))
	require.NoError(t, room.CheckApplicant(member, true))
	require.NoError(t, room.CheckApplicant(linked, false))
	require.ErrorIs(t, room.CheckApplicant(guest, false), domain.ErrUnlinkedNotAllowed)
	require.ErrorIs(t, room.CheckApplicant(member, false), domain.ErrUnlinkedNotAllowed)
	room.Timing = domain.TimingScheduled
	require.ErrorIs(t, room.CheckApplicant(guest, true), domain.ErrGuestNotAllowed)
	require.NoError(t, room.CheckApplicant(linked, false))
}

func TestPolicy_OpenRoomChannelPublic(t *testing.T) {
	quick := domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	standard := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	for _, tc := range []struct {
		name               string
		policy             domain.Policy
		password, approval bool
		want               bool
	}{
		{"快速開放房", quick, false, false, true},
		{"快速密碼房", quick, true, false, false},
		{"快速審核房", quick, false, true, false},
		{"一般隊伍即使沒有密碼也不公開", standard, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.policy.OpenRoomChannelPublic(tc.password, tc.approval))
		})
	}
}

func TestPolicy_Lobby(t *testing.T) {
	standard := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	quick := domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	scheduled := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingScheduled}
	guild := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}
	for _, tc := range []struct {
		name               string
		policy             domain.Policy
		status             domain.Status
		password, approval bool
		card, join         bool
	}{
		{"一般開放房", standard, domain.StatusRecruiting, false, false, true, true},
		{"快速開放房", quick, domain.StatusRecruiting, false, false, true, true},
		{"預約房只顯示頻道", scheduled, domain.StatusRecruiting, false, false, true, false},
		{"公會房", guild, domain.StatusRecruiting, false, false, false, false},
		{"密碼房", standard, domain.StatusRecruiting, true, false, false, false},
		{"審核房", quick, domain.StatusRecruiting, false, true, false, false},
		{"隱藏", standard, domain.StatusHidden, false, false, false, false},
		{"已結束", quick, domain.StatusClosed, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.card, tc.policy.CardChannelPublic(tc.status, tc.password, tc.approval))
			require.Equal(t, tc.join, tc.policy.QuickJoinAllowed(tc.status, tc.password, tc.approval))
		})
	}
}

func TestPolicy_CanConfirmLiveness(t *testing.T) {
	standard := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	scheduled := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingScheduled}
	quick := domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	guild := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}
	for _, tc := range []struct {
		name                 string
		policy               domain.Policy
		member, leader, want bool
	}{
		{"一般隊長", standard, true, true, true},
		{"一般隊員", standard, true, false, true},
		{"預約隊員", scheduled, true, false, true},
		{"一般隊伍非成員", standard, false, false, false},
		{"快速房主", quick, true, true, true},
		{"快速隊員", quick, true, false, false},
		{"快速隊伍看房者", quick, false, false, false},
		{"房主已無成員資格", quick, false, true, false},
		{"公會隊長", guild, true, true, true},
		{"公會隊員", guild, true, false, true},
		{"公會未在隊", guild, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.policy.CanConfirmLiveness(tc.member, tc.leader))
		})
	}
}

func TestPolicy_CanManage(t *testing.T) {
	standardPublic := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	guild := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}
	quick := domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}

	for _, tc := range []struct {
		name         string
		policy       domain.Policy
		leader       bool
		guildOfficer bool
		want         bool
	}{
		{"公開隊伍的隊長", standardPublic, true, false, true},
		{"公開隊伍的一般成員", standardPublic, false, false, false},
		{"公開隊伍的公會幹部不因此有權限", standardPublic, false, true, false},
		{"公會隊伍的隊長", guild, true, false, true},
		{"公會隊伍的會長或幹部", guild, false, true, true},
		{"公會隊伍的一般成員", guild, false, false, false},
		{"快速隊伍的房主", quick, true, false, true},
		{"快速隊伍的非房主", quick, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.policy.CanManage(tc.leader, tc.guildOfficer))
		})
	}
}
