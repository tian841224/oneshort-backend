// 用途：隊伍聚合建立規則的單元測試（純函式，不需要資料庫）：預期值直接寫成具體值。

package domain_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// validInput 是一份合法的一般公開即時 BOSS 隊伍（兩格），各測試在它上面改一個欄位。
func validInput() domain.NewInput {
	return domain.NewInput{
		ID:               uuid.MustParse("00000000-0000-7000-8000-000000000001"),
		SlotIDs:          []uuid.UUID{uuid.MustParse("00000000-0000-7000-8000-0000000000a1"), uuid.MustParse("00000000-0000-7000-8000-0000000000a2")},
		LeaderMemberID:   uuid.MustParse("00000000-0000-7000-8000-0000000000b1"),
		LeaderCharacter:  uuid.MustParse("00000000-0000-7000-8000-0000000000c1"),
		Kind:             domain.KindStandard,
		Scope:            domain.ScopePublic,
		Type:             domain.TypeBoss,
		TargetRaidID:     ptr(uuid.MustParse("00000000-0000-7000-8000-0000000000d1")),
		Title:            "週末練王",
		Slots:            []domain.SlotInput{{}, {}},
		AllowUnlinked:    true,
		Now:              now,
		RequiresApproval: false,
	}
}

// fieldsOf 取出驗證錯誤涉及的欄位名稱。
func fieldsOf(t *testing.T, err error) []string {
	t.Helper()
	var ae *apperr.Error
	require.ErrorAs(t, err, &ae)
	require.Equal(t, domain.ErrInvalid.Code, ae.Code)
	out := make([]string, len(ae.Fields))
	for i, f := range ae.Fields {
		out[i] = f.Field
	}
	return out
}

func TestNew_StandardImmediateTwoSlots(t *testing.T) {
	p, err := domain.New(validInput())
	require.NoError(t, err)
	s := p.Snapshot()

	require.Equal(t, domain.StatusRecruiting, s.Status)
	require.EqualValues(t, 1, s.Revision)
	require.Equal(t, domain.TimingImmediate, s.Timing)
	require.Nil(t, s.ScheduledAt)
	require.Equal(t, now.Add(24*time.Hour), s.ActiveUntil)
	require.Equal(t, now, s.LastActivityAt)
	require.Equal(t, "週末練王", s.Title)
	require.Len(t, s.Slots, 2)
	require.EqualValues(t, 1, s.Slots[0].SlotOrder)
	require.EqualValues(t, 2, s.Slots[1].SlotOrder)
	require.Empty(t, s.Slots[0].JobClassIDs, "空陣列代表不限職業")

	require.Equal(t, uuid.MustParse("00000000-0000-7000-8000-0000000000c1"), s.Leader.CharacterID)
	require.Equal(t, s.Slots[0].ID, s.Leader.SlotID, "建立時隊長佔第一格")
	require.True(t, s.Leader.Exclusive, "即時隊伍的隊長佔用活動排他")
}

func TestNew_SingleSlotIsActiveImmediately(t *testing.T) {
	in := validInput()
	in.Slots = []domain.SlotInput{{}}
	in.SlotIDs = in.SlotIDs[:1]
	p, err := domain.New(in)
	require.NoError(t, err)
	require.Equal(t, domain.StatusActive, p.Snapshot().Status, "席位全滿建立時就是 ACTIVE")
}

func TestNew_ScheduledPartyDoesNotTakeExclusive(t *testing.T) {
	in := validInput()
	start := now.Add(48 * time.Hour)
	in.ScheduledAt = &start
	p, err := domain.New(in)
	require.NoError(t, err)
	s := p.Snapshot()
	require.Equal(t, domain.TimingScheduled, s.Timing)
	require.Equal(t, start, *s.ScheduledAt)
	require.Equal(t, start.Add(24*time.Hour), s.ActiveUntil)
	require.False(t, s.Leader.Exclusive)
	require.Equal(t, domain.StatusRecruiting, s.Status, "預約隊伍的初始狀態也只看席位")
}

func TestNew_ScheduledAtMustBeInTheFuture(t *testing.T) {
	for name, at := range map[string]time.Time{"過去": now.Add(-time.Minute), "現在": now} {
		t.Run(name, func(t *testing.T) {
			in := validInput()
			in.ScheduledAt = &at
			_, err := domain.New(in)
			require.Equal(t, []string{"scheduled_at"}, fieldsOf(t, err))
		})
	}
}

func TestNew_QuickPartyClearsSlotConditions(t *testing.T) {
	in := validInput()
	in.Kind = domain.KindQuick
	in.Slots = []domain.SlotInput{
		{JobClassIDs: []int16{1, 2}, MinLevel: ptr(int16(10)), MaxLevel: ptr(int16(50)), IsRequired: true, Note: "要補師"},
		{},
	}
	p, err := domain.New(in)
	require.NoError(t, err)
	slot := p.Snapshot().Slots[0]
	require.Empty(t, slot.JobClassIDs)
	require.Nil(t, slot.MinLevel)
	require.Nil(t, slot.MaxLevel)
	require.False(t, slot.IsRequired)
	require.Equal(t, "要補師", slot.Note, "備註不是加入條件，保留")
}

func TestNew_QuickPartyRules(t *testing.T) {
	scheduled := now.Add(time.Hour)
	for name, mutate := range map[string]func(*domain.NewInput){
		"不能預約":      func(in *domain.NewInput) { in.ScheduledAt = &scheduled },
		"密碼與審核不能同時": func(in *domain.NewInput) { in.RequiresPassword, in.Password, in.RequiresApproval = true, "1234", true },
	} {
		t.Run(name, func(t *testing.T) {
			in := validInput()
			in.Kind = domain.KindQuick
			mutate(&in)
			_, err := domain.New(in)
			require.Error(t, err)
			require.Equal(t, domain.ErrInvalid.Code, apperr.CodeOf(err))
		})
	}
}

func TestNew_RejectsPasswordAndApprovalCoexistence(t *testing.T) {
	guildID := uuid.New()
	future := now.Add(24 * time.Hour)
	cases := []struct {
		name   string
		mutate func(*domain.NewInput)
	}{
		{"一般公開即時", func(*domain.NewInput) {}},
		{"一般公開預約", func(in *domain.NewInput) { in.ScheduledAt = &future }},
		{"公會即時", func(in *domain.NewInput) { in.Scope, in.GuildID = domain.ScopeGuild, &guildID }},
		{"公會預約", func(in *domain.NewInput) { in.Scope, in.GuildID, in.ScheduledAt = domain.ScopeGuild, &guildID, &future }},
		{"快速", func(in *domain.NewInput) { in.Kind = domain.KindQuick }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			tc.mutate(&in)
			in.RequiresPassword, in.Password, in.RequiresApproval = true, "1234", true
			_, err := domain.New(in)
			require.Equal(t, []string{"requires_approval"}, fieldsOf(t, err))
		})
	}
}

func TestNew_Validation(t *testing.T) {
	long := func(n int) string { return strings.Repeat("字", n) }
	cases := []struct {
		name   string
		mutate func(*domain.NewInput)
		fields []string
	}{
		{"公會隊伍缺少所屬公會", func(in *domain.NewInput) { in.Scope = domain.ScopeGuild }, []string{"guild_id"}},
		{"標題為空白", func(in *domain.NewInput) { in.Title = "   " }, []string{"title"}},
		{"標題 65 字", func(in *domain.NewInput) { in.Title = long(65) }, []string{"title"}},
		{"備註 501 字", func(in *domain.NewInput) { in.Note = long(501) }, []string{"note"}},
		{"沒有席位", func(in *domain.NewInput) { in.Slots, in.SlotIDs = nil, nil }, []string{"slots"}},
		{"席位 7 格", func(in *domain.NewInput) {
			in.Slots = make([]domain.SlotInput, 7)
			in.SlotIDs = make([]uuid.UUID, 7)
		}, []string{"slots"}},
		{"頻道不是數字", func(in *domain.NewInput) { in.Channel = ptr("12a") }, []string{"channel"}},
		{"頻道超過 4 位", func(in *domain.NewInput) { in.Channel = ptr("12345") }, []string{"channel"}},
		{"頻道為空字串", func(in *domain.NewInput) { in.Channel = ptr("") }, []string{"channel"}},
		{"要求密碼但沒給", func(in *domain.NewInput) { in.RequiresPassword = true }, []string{"password"}},
		{"密碼超過 20 字", func(in *domain.NewInput) { in.RequiresPassword, in.Password = true, long(21) }, []string{"password"}},
		{"沒開密碼卻給了密碼", func(in *domain.NewInput) { in.Password = "1234" }, []string{"password"}},
		{"BOSS 同時指定清單與自訂名稱", func(in *domain.NewInput) { in.TargetCustomName = ptr("自訂") }, []string{"target"}},
		{"BOSS 沒有目標", func(in *domain.NewInput) { in.TargetRaidID = nil }, []string{"target"}},
		{"BOSS 不能指定地圖", func(in *domain.NewInput) { in.TargetMapID = ptr(int32(1)) }, []string{"target"}},
		{"TRAINING 沒有地圖", func(in *domain.NewInput) { in.Type, in.TargetRaidID = domain.TypeTraining, nil }, []string{"target"}},
		{"TRAINING 不能指定 Boss", func(in *domain.NewInput) { in.Type, in.TargetMapID = domain.TypeTraining, ptr(int32(1)) }, []string{"target"}},
		{"自訂目標名稱 65 字", func(in *domain.NewInput) { in.TargetRaidID, in.TargetCustomName = nil, ptr(long(65)) }, []string{"target"}},
		{"最低等級 0", func(in *domain.NewInput) { in.Slots[0].MinLevel = ptr(int16(0)) }, []string{"slots[0].min_level"}},
		{"最高等級 201", func(in *domain.NewInput) { in.Slots[1].MaxLevel = ptr(int16(201)) }, []string{"slots[1].max_level"}},
		{"最低高於最高", func(in *domain.NewInput) {
			in.Slots[0].MinLevel, in.Slots[0].MaxLevel = ptr(int16(80)), ptr(int16(70))
		}, []string{"slots[0].max_level"}},
		{"席位備註 501 字", func(in *domain.NewInput) { in.Slots[0].Note = long(501) }, []string{"slots[0].note"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			tc.mutate(&in)
			_, err := domain.New(in)
			require.Equal(t, tc.fields, fieldsOf(t, err))
		})
	}
}

func TestNew_BoundariesAreAccepted(t *testing.T) {
	in := validInput()
	in.Title = strings.Repeat("字", 64)
	in.Note = strings.Repeat("字", 500)
	in.Channel = ptr("0001")
	in.Slots = make([]domain.SlotInput, 6)
	in.SlotIDs = make([]uuid.UUID, 6)
	for i := range in.SlotIDs {
		in.SlotIDs[i] = uuid.New()
	}
	in.Slots[0] = domain.SlotInput{MinLevel: ptr(int16(1)), MaxLevel: ptr(int16(200)), Note: strings.Repeat("字", 500)}
	in.Slots[1] = domain.SlotInput{MinLevel: ptr(int16(50)), MaxLevel: ptr(int16(50))}
	_, err := domain.New(in)
	require.NoError(t, err)
}

func TestNew_TrainingAndCustomTargets(t *testing.T) {
	in := validInput()
	in.Type, in.TargetRaidID, in.TargetMapID = domain.TypeTraining, nil, ptr(int32(7))
	_, err := domain.New(in)
	require.NoError(t, err)

	in = validInput()
	in.Type, in.TargetRaidID, in.TargetCustomName = domain.TypeGroup, nil, ptr("自訂任務")
	_, err = domain.New(in)
	require.NoError(t, err)
}

func TestNew_JobClassIDsAreNormalized(t *testing.T) {
	in := validInput()
	in.Slots[0].JobClassIDs = []int16{5, 3, 5, 1}
	p, err := domain.New(in)
	require.NoError(t, err)
	require.Equal(t, []int16{1, 3, 5}, p.Snapshot().Slots[0].JobClassIDs, "排序並去除重複")
}

func TestNew_RejectsMismatchedIDs(t *testing.T) {
	in := validInput()
	in.SlotIDs = in.SlotIDs[:1]
	_, err := domain.New(in)
	require.Error(t, err)
	require.NotEqual(t, domain.ErrInvalid.Code, apperr.CodeOf(err), "這是程式錯誤，不是使用者輸入錯誤")
}

func TestSnapshot_IsACopy(t *testing.T) {
	in := validInput()
	in.Slots[0].JobClassIDs = []int16{1}
	p, err := domain.New(in)
	require.NoError(t, err)

	s := p.Snapshot()
	s.Slots[0].JobClassIDs[0] = 99
	s.Slots = s.Slots[:0]
	require.Equal(t, []int16{1}, p.Snapshot().Slots[0].JobClassIDs, "改動快照不能影響聚合")
	require.Len(t, p.Snapshot().Slots, 2)
}

func TestParseEnums(t *testing.T) {
	k, err := domain.ParseKind("QUICK")
	require.NoError(t, err)
	require.Equal(t, domain.KindQuick, k)
	s, err := domain.ParseScope("GUILD")
	require.NoError(t, err)
	require.Equal(t, domain.ScopeGuild, s)
	ty, err := domain.ParseType("TRAINING")
	require.NoError(t, err)
	require.Equal(t, domain.TypeTraining, ty)
	st, err := domain.ParseStatus("HIDDEN")
	require.NoError(t, err)
	require.Equal(t, domain.StatusHidden, st)

	for name, parse := range map[string]func() error{
		"kind":   func() error { _, err := domain.ParseKind("quick"); return err },
		"scope":  func() error { _, err := domain.ParseScope(""); return err },
		"type":   func() error { _, err := domain.ParseType("RAID"); return err },
		"status": func() error { _, err := domain.ParseStatus("OPEN"); return err },
	} {
		err := parse()
		require.Error(t, err)
		require.Equal(t, []string{name}, fieldsOf(t, err))
	}
}

func TestCheckSlotCount(t *testing.T) {
	for _, n := range []int{1, 6} {
		require.NoError(t, domain.CheckSlotCount(n))
	}
	for _, n := range []int{-1, 0, 7, 100000} {
		require.Equal(t, []string{"slots"}, fieldsOf(t, domain.CheckSlotCount(n)), "n=%d", n)
	}
}

func TestNew_SlotIsOpen(t *testing.T) {
	t.Run("第一席不可關閉招募", func(t *testing.T) {
		in := validInput()
		in.Slots[0].IsOpen = ptr(false)
		_, err := domain.New(in)
		require.Equal(t, []string{"slots[0].is_open"}, fieldsOf(t, err))
	})

	t.Run("已安排分身角色的席位不可關閉招募", func(t *testing.T) {
		in := validInput()
		alt := uuid.MustParse("00000000-0000-7000-8000-0000000000c2")
		in.Slots[1].CharacterID = &alt
		in.Slots[1].IsOpen = ptr(false)
		_, err := domain.New(in)
		require.Equal(t, []string{"slots[1].is_open"}, fieldsOf(t, err))
	})

	t.Run("關閉全部空位不計入招募中缺額，建立即為 ACTIVE", func(t *testing.T) {
		in := validInput()
		in.Slots[1].IsOpen = ptr(false)
		p, err := domain.New(in)
		require.NoError(t, err)
		s := p.Snapshot()
		require.True(t, s.Slots[0].IsOpen)
		require.False(t, s.Slots[1].IsOpen)
		require.Equal(t, domain.StatusActive, s.Status)
	})
}
