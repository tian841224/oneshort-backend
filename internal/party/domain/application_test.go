package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func i16(v int16) *int16 { return &v }

func opening(order int16, jobs []int16, lo, hi *int16) domain.SlotOpening {
	return domain.SlotOpening{ID: uuid.New(), Order: order, JobClassIDs: jobs, MinLevel: lo, MaxLevel: hi}
}

func TestSlotOpening_Accepts(t *testing.T) {
	tests := []struct {
		name string
		slot domain.SlotOpening
		who  domain.Candidate
		want bool
	}{
		{"不限職業與等級", opening(1, nil, nil, nil), domain.Candidate{JobClassID: 100, Level: 1}, true},
		{"職業與等級都符合", opening(1, []int16{100}, i16(50), i16(100)), domain.Candidate{JobClassID: 100, Level: 50}, true},
		{"等級剛好等於下限", opening(1, nil, i16(50), i16(100)), domain.Candidate{JobClassID: 1, Level: 50}, true},
		{"等級剛好等於上限", opening(1, nil, i16(50), i16(100)), domain.Candidate{JobClassID: 1, Level: 100}, true},
		{"等級低於下限", opening(1, nil, i16(50), i16(100)), domain.Candidate{JobClassID: 1, Level: 49}, false},
		{"等級高於上限", opening(1, nil, i16(50), i16(100)), domain.Candidate{JobClassID: 1, Level: 101}, false},
		{"只有下限，等級夠高", opening(1, nil, i16(50), nil), domain.Candidate{JobClassID: 1, Level: 200}, true},
		{"只有上限，等級夠低", opening(1, nil, nil, i16(80)), domain.Candidate{JobClassID: 1, Level: 1}, true},
		{"職業不符", opening(1, []int16{200}, nil, nil), domain.Candidate{JobClassID: 100, Level: 60}, false},
		{"同一條轉職線的其他階段不符合（主教條件、祭司角色）", opening(1, []int16{232}, nil, nil), domain.Candidate{JobClassID: 231, Level: 128}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, tc.slot.Accepts(tc.who)) })
	}
}

func TestBestSlot(t *testing.T) {
	who := domain.Candidate{JobClassID: 100, Level: 60}

	t.Run("有明確職業要求且符合者優先於不限職業", func(t *testing.T) {
		any1 := opening(1, nil, nil, nil)
		explicit := opening(2, []int16{100}, nil, nil)
		got, ok := domain.BestSlot([]domain.SlotOpening{any1, explicit}, who)
		require.True(t, ok)
		require.Equal(t, explicit.ID, got.ID)
	})
	t.Run("同為明確職業時等級區間較窄者優先", func(t *testing.T) {
		wide := opening(1, []int16{100}, i16(1), i16(200))
		narrow := opening(2, []int16{100}, i16(50), i16(70))
		got, ok := domain.BestSlot([]domain.SlotOpening{wide, narrow}, who)
		require.True(t, ok)
		require.Equal(t, narrow.ID, got.ID)
	})
	t.Run("沒設上下限時以 1 與 200 計算區間寬度", func(t *testing.T) {
		unbounded := opening(1, nil, nil, nil)        // 1–200，寬 199
		halfBounded := opening(2, nil, i16(100), nil) // 100–200，寬 100，但 60 級不符
		lowOnly := opening(3, nil, nil, i16(100))     // 1–100，寬 99
		got, ok := domain.BestSlot([]domain.SlotOpening{unbounded, halfBounded, lowOnly}, who)
		require.True(t, ok)
		require.Equal(t, lowOnly.ID, got.ID)
	})
	t.Run("條件都相同時席位順序較前者優先", func(t *testing.T) {
		second := opening(2, nil, nil, nil)
		first := opening(1, nil, nil, nil)
		got, ok := domain.BestSlot([]domain.SlotOpening{second, first}, who)
		require.True(t, ok)
		require.Equal(t, first.ID, got.ID)
	})
	t.Run("沒有任何相容席位", func(t *testing.T) {
		_, ok := domain.BestSlot([]domain.SlotOpening{opening(1, []int16{200}, nil, nil)}, who)
		require.False(t, ok)
		_, ok = domain.BestSlot(nil, who)
		require.False(t, ok)
	})
}

func TestPolicy_DirectJoinAndToggleSlotOpen(t *testing.T) {
	for _, kind := range []domain.Kind{domain.KindStandard, domain.KindQuick} {
		p := domain.Policy{Kind: kind, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
		require.True(t, p.DirectJoinAllowed(false), "免審核開放房與密碼房皆可直接加入")
		require.False(t, p.DirectJoinAllowed(true), "審核房不得直接加入")
		require.True(t, p.CanManage(true, false), "只有房主可切換公開隊伍的席位招募開關")
		require.False(t, p.CanManage(false, false), "非房主不得切換公開隊伍的席位招募開關")
		require.False(t, p.CanManage(false, true), "公會職務不影響公開隊伍的管理權")
	}
}

func TestPolicy_ApplicationAllowed(t *testing.T) {
	std := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	quick := domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	require.True(t, std.ApplicationAllowed(false), "一般隊伍一律走申請，免審核時同交易自動接受")
	require.True(t, std.ApplicationAllowed(true))
	require.True(t, quick.ApplicationAllowed(true), "快速隊伍需審核時走申請")
	require.False(t, quick.ApplicationAllowed(false), "快速隊伍免審核時只能直接加入")
}

func TestStatusAfterOccupancy(t *testing.T) {
	tests := []struct {
		name     string
		current  domain.Status
		slots    int
		occupied int
		want     domain.Status
	}{
		{"招募中補滿變已滿員", domain.StatusRecruiting, 2, 2, domain.StatusActive},
		{"已滿員有空位回招募中", domain.StatusActive, 2, 1, domain.StatusRecruiting},
		{"招募中未滿維持", domain.StatusRecruiting, 3, 2, domain.StatusRecruiting},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.AfterActivity(tc.current, nil, nil, tc.slots, tc.occupied)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Status)
		})
	}
}

func TestPolicy_PasswordExempt(t *testing.T) {
	p := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	require.True(t, p.PasswordExempt(true), "隊長帳號本人免密碼")
	require.False(t, p.PasswordExempt(false))
}
