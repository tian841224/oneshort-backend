// 用途：PartyPolicy 的表格測試。預期值直接抄自規則矩陣，不用正式程式碼的算法算出來。

package domain_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestPolicy_Matrix(t *testing.T) {
	type row struct {
		name              string
		policy            domain.Policy
		guestsMayCreate   bool
		slotConditions    bool
		exclusive         bool
		passwordAndApprov bool
		inPublicList      bool
	}
	rows := []row{
		{"一般公開即時", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}, true, true, true, true, true},
		{"一般公開預約", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingScheduled}, false, true, false, true, true},
		{"公會即時", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}, false, true, true, true, false},
		{"公會預約", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}, false, true, false, true, false},
		{"快速", domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}, true, false, true, false, true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			require.Equal(t, r.guestsMayCreate, r.policy.GuestsMayParticipate(), "開放訪客參與、訪客可建立")
			require.Equal(t, r.slotConditions, r.policy.SlotConditionsAllowed(), "席位可設職業、等級、必填")
			require.Equal(t, r.exclusive, r.policy.Exclusive(), "加入佔用活動排他")
			require.Equal(t, r.passwordAndApprov, r.policy.PasswordAndApprovalMayCoexist(), "密碼與審核同時為 true")
			require.Equal(t, r.inPublicList, r.policy.InPublicList(), "出現在公開列表")
		})
	}
}

func TestPolicy_Supported(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy domain.Policy
		want   bool
	}{
		{"公開即時", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}, true},
		{"公開預約", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingScheduled}, true},
		{"快速", domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}, true},
		{"公會預約", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}, true},
		{"公會即時", domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}, true},
		{"公會禁止快速隊伍", domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}, false},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, tc.policy.Supported()) })
	}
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

func TestPolicy_VisitorsAllowed(t *testing.T) {
	require.True(t, domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}.VisitorsAllowed())
	require.False(t, domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopeGuild, Timing: domain.TimingImmediate}.VisitorsAllowed())
	require.False(t, domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}.VisitorsAllowed())
	require.False(t, domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}.VisitorsAllowed())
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
