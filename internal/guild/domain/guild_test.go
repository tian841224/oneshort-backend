// 用途：驗證 guild domain 的輸入規則、三態部分更新、密碼切換、聚合不變量與領域事件。

package domain_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestJoinModeAndRole(t *testing.T) {
	for _, raw := range []string{"OPEN", "PASSWORD", "APPROVAL"} {
		m, err := domain.ParseJoinMode(raw)
		require.NoError(t, err)
		require.True(t, m.Valid())
	}
	_, err := domain.ParseJoinMode("INVITE")
	testkit.RequireCode(t, err, domain.ErrJoinModeInvalid.Code)
	require.False(t, domain.JoinMode("INVITE").Valid())

	require.True(t, domain.RoleLeader.Valid())
	require.True(t, domain.RoleOfficer.Valid())
	require.True(t, domain.RoleMember.Valid())
	require.False(t, domain.Role("ADMIN").Valid())

	require.True(t, domain.RoleLeader.IsOfficerOrHigher())
	require.True(t, domain.RoleOfficer.IsOfficerOrHigher())
	require.False(t, domain.RoleMember.IsOfficerOrHigher())
	require.False(t, domain.Role("").IsOfficerOrHigher())
}

func TestFieldValidators(t *testing.T) {
	t.Run("名稱驗證", func(t *testing.T) {
		got, err := domain.ValidateName("  楓葉冒險團  ")
		require.NoError(t, err)
		require.Equal(t, "楓葉冒險團", got)

		_, err = domain.ValidateName("   ")
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)

		_, err = domain.ValidateName(strings.Repeat("字", 65))
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)

		for _, bad := range []string{"聖光\x00團", "聖光\n團"} {
			_, err = domain.ValidateName(bad)
			testkit.RequireCode(t, err, domain.ErrInvalid.Code)
		}

		got, err = domain.ValidateName(strings.Repeat("字", 64))
		require.NoError(t, err)
		require.Len(t, []rune(got), 64)
	})

	t.Run("描述 HTML 驗證", func(t *testing.T) {
		got, err := domain.ValidateDescription(domain.SanitizedHTML{HTML: "", VisibleRunes: 0})
		require.NoError(t, err)
		require.Nil(t, got)

		got, err = domain.ValidateDescription(domain.SanitizedHTML{HTML: "<p>歡迎</p>", VisibleRunes: 2})
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, "<p>歡迎</p>", *got)

		_, err = domain.ValidateDescription(domain.SanitizedHTML{HTML: "<p>x</p>", VisibleRunes: 2001})
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)

		_, err = domain.ValidateDescription(domain.SanitizedHTML{HTML: strings.Repeat("a", 4001), VisibleRunes: 10})
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)

		_, err = domain.ValidateDescription(domain.SanitizedHTML{HTML: "<p>a\x00b</p>", VisibleRunes: 2})
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)
	})

	t.Run("圖示網址驗證", func(t *testing.T) {
		for _, empty := range []string{"", "   "} {
			got, err := domain.ValidateIconURL(empty)
			require.NoError(t, err)
			require.Nil(t, got)
		}

		got, err := domain.ValidateIconURL("  https://cdn.example.com/icon.png  ")
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, "https://cdn.example.com/icon.png", *got)

		for _, bad := range []string{
			"http://example.com/a.png",
			"HTTPS://example.com/a.png",
			"javascript:alert(1)",
			"data:image/png;base64,abc",
			"https://",
			"https://user:pass@example.com/a.png",
			"https://example.com/a b.png",
			"https://" + strings.Repeat("a", 505),
		} {
			_, err := domain.ValidateIconURL(bad)
			testkit.RequireCode(t, err, domain.ErrInvalid.Code)
		}
	})

	t.Run("人數上限與最低等級", func(t *testing.T) {
		zero := int32(0)
		gotCap, err := domain.ValidateCapacity(&zero, 10)
		require.NoError(t, err)
		require.Nil(t, gotCap)

		gotCap, err = domain.ValidateCapacity(nil, 10)
		require.NoError(t, err)
		require.Nil(t, gotCap)

		neg := int32(-1)
		_, err = domain.ValidateCapacity(&neg, 1)
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)

		over := int32(501)
		_, err = domain.ValidateCapacity(&over, 1)
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)

		tooSmall := int32(2)
		_, err = domain.ValidateCapacity(&tooSmall, 3)
		testkit.RequireCode(t, err, domain.ErrCapacityTooSmall.Code)

		require.NoError(t, domain.ValidateMinLevel(0))
		require.NoError(t, domain.ValidateMinLevel(200))
		testkit.RequireCode(t, domain.ValidateMinLevel(-1), domain.ErrInvalid.Code)
		testkit.RequireCode(t, domain.ValidateMinLevel(201), domain.ErrInvalid.Code)
	})

	t.Run("密碼長度驗證", func(t *testing.T) {
		require.NoError(t, domain.ValidatePassword("1234"))
		require.NoError(t, domain.ValidatePassword(strings.Repeat("密", 20)))
		require.NoError(t, domain.ValidatePassword(strings.Repeat("🔥", 18)))
		testkit.RequireCode(t, domain.ValidatePassword(""), domain.ErrInvalid.Code)
		testkit.RequireCode(t, domain.ValidatePassword(strings.Repeat("密", 21)), domain.ErrInvalid.Code)
		testkit.RequireCode(t, domain.ValidatePassword(strings.Repeat("🔥", 19)), domain.ErrInvalid.Code)
	})
}

func TestGuildAnnouncement_WriterRoles(t *testing.T) {
	member := domain.Actor{HasSession: true, IsMemberAccount: true}
	for _, tc := range []struct {
		name  string
		actor domain.Actor
		role  domain.Role
		code  string
	}{
		{"未登入", domain.Actor{}, domain.RoleLeader, "ACCESS_SESSION_REQUIRED"},
		{"訪客", domain.Actor{HasSession: true}, domain.RoleOfficer, "ACCESS_MEMBER_REQUIRED"},
		{"非公會成員", member, "", "GUILD_NOT_FOUND"},
		{"一般成員", member, domain.RoleMember, "GUILD_FORBIDDEN"},
		{"管理員仍需職務", domain.Actor{HasSession: true, IsMemberAccount: true, IsAdmin: true}, domain.RoleMember, "GUILD_FORBIDDEN"},
		{"幹部", member, domain.RoleOfficer, ""},
		{"會長", member, domain.RoleLeader, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := domain.RequireGuildOfficer(tc.actor, tc.role)
			if tc.code == "" {
				require.NoError(t, err)
				return
			}
			testkit.RequireCode(t, err, tc.code)
		})
	}
}

func TestGuildAnnouncement_FieldsAndAuthors(t *testing.T) {
	id, author, other := uuid.New(), uuid.New(), uuid.New()
	g := domain.Rehydrate(domain.Snapshot{ID: uuid.New(), IsActive: true})
	officer := domain.AnnouncementWriter{Role: domain.RoleOfficer, AccountID: author}
	body := func(html string, visible int) opt.Optional[domain.SanitizedHTML] {
		return opt.Of(domain.SanitizedHTML{HTML: html, VisibleRunes: visible})
	}
	fields := domain.AnnouncementPatch{
		Title: opt.Of(strings.Repeat("字", 128)),
	}
	testkit.RequireCode(t, g.CreateAnnouncement(id, fields), "GUILD_INVALID")
	require.Empty(t, g.PullEvents())
	fields.Body = body(strings.Repeat("字", 10000), 10000)
	require.NoError(t, g.CreateAnnouncement(id, fields))
	require.Len(t, g.PullEvents(), 1)
	nullPinned := fields
	nullPinned.Pinned = opt.Null[bool]()
	testkit.RequireCode(t, g.CreateAnnouncement(id, nullPinned), "GUILD_INVALID")
	require.Empty(t, g.PullEvents())
	for name, patch := range map[string]domain.AnnouncementPatch{
		"沒有修改欄位": {},
		"空白標題":   {Title: opt.Of(" \t\u3000")},
		"無效字元":   {Title: opt.Of("a\x00b")},
		"標題過長":   {Title: opt.Of(strings.Repeat("字", 129))},
		"無可見文字":  {Body: body("<p></p>", 0)},
		"可見文字過長": {Body: body(strings.Repeat("文", 10001), 10001)},
		"內文過長":   {Body: body(strings.Repeat("<b>字</b>", 2500)+"字", 2501)},
		"置頂空值":   {Pinned: opt.Null[bool]()},
		"標題空值":   {Title: opt.Null[string]()},
		"內文空值":   {Body: opt.Null[domain.SanitizedHTML]()},
	} {
		t.Run(name, func(t *testing.T) {
			testkit.RequireCode(t, g.UpdateAnnouncement(id, officer, &author, patch), "GUILD_INVALID")
			require.Empty(t, g.PullEvents())
		})
	}
	for _, owner := range []*uuid.UUID{nil, &other} {
		testkit.RequireCode(t, g.UpdateAnnouncement(id, officer, owner, fields), "GUILD_FORBIDDEN")
		testkit.RequireCode(t, g.DeleteAnnouncement(id, officer, owner), "GUILD_FORBIDDEN")
		require.Empty(t, g.PullEvents())
		require.NoError(t, g.UpdateAnnouncement(id, officer, owner, domain.AnnouncementPatch{Pinned: opt.Of(false)}))
		require.Len(t, g.PullEvents(), 1)
	}
	leader := domain.AnnouncementWriter{Role: domain.RoleLeader, AccountID: other}
	member := domain.AnnouncementWriter{Role: domain.RoleMember, AccountID: author}
	testkit.RequireCode(t, g.UpdateAnnouncement(id, member, &author, domain.AnnouncementPatch{Pinned: opt.Of(true)}), "GUILD_FORBIDDEN")
	require.Empty(t, g.PullEvents())
	require.NoError(t, g.DeleteAnnouncement(id, leader, nil))
	require.Len(t, g.PullEvents(), 1)
}

func TestNewGuild_And_Disband(t *testing.T) {
	now := testkit.DefaultNow
	gid := uuid.New()
	creator := uuid.New()

	g, err := domain.NewGuild(domain.NewInput{
		ID:        gid,
		CreatorID: creator,
		Name:      "測試公會",
		JoinMode:  domain.JoinModeOpen,
		MinLevel:  10,
		Now:       now,
	})
	require.NoError(t, err)

	snap := g.Snapshot()
	require.Equal(t, gid, snap.ID)
	require.Equal(t, "測試公會", snap.Name)
	require.True(t, snap.IsActive)
	require.Equal(t, int16(10), snap.MinLevel)
	require.Equal(t, []domain.Event{domain.GuildCreatedEvent{GuildID: gid}}, g.PullEvents())
	require.Empty(t, g.PullEvents())

	// 密碼模式未提供雜湊被拒。
	_, err = domain.NewGuild(domain.NewInput{
		ID:        uuid.New(),
		CreatorID: creator,
		Name:      "密碼公會",
		JoinMode:  domain.JoinModePassword,
		Now:       now,
	})
	testkit.RequireCode(t, err, domain.ErrPasswordRequired.Code)

	// 解散成功後再解散回 NotFound。
	require.NoError(t, g.Disband(now.Add(time.Minute)))
	require.False(t, g.Snapshot().IsActive)
	require.Equal(t, []domain.Event{domain.GuildDisbandedEvent{GuildID: gid}}, g.PullEvents())
	testkit.RequireCode(t, g.Disband(now.Add(2*time.Minute)), domain.ErrNotFound.Code)
}

func TestGuild_UpdateThreeStateAndPasswords(t *testing.T) {
	now := testkit.DefaultNow
	gid := uuid.New()
	creator := uuid.New()
	desc := "<p>原始介紹</p>"
	icon := "https://example.com/old.png"
	cap30 := int32(30)

	g := domain.Rehydrate(domain.Snapshot{
		ID:              gid,
		Name:            "原始公會",
		DescriptionHTML: &desc,
		IconURL:         &icon,
		JoinMode:        domain.JoinModeOpen,
		Capacity:        &cap30,
		MinLevel:        50,
		IsActive:        true,
		CreatedBy:       &creator,
		CreatedAt:       now,
		UpdatedAt:       now,
	})

	// 1. 切入 PASSWORD 沒帶密碼 → 拒絕，且快照不變。
	err := g.Update(domain.UpdatePatch{
		JoinMode: opt.Of(domain.JoinModePassword),
	}, 5, now.Add(time.Minute))
	testkit.RequireCode(t, err, domain.ErrPasswordRequired.Code)
	require.Equal(t, domain.JoinModeOpen, g.Snapshot().JoinMode)
	require.Empty(t, g.PullEvents())

	// 2. 切入 PASSWORD 並帶密碼，同時測試三態清空與重設。
	hash1 := "bcrypt-hash-1"
	err = g.Update(domain.UpdatePatch{
		Description: opt.Of(domain.SanitizedHTML{}), // 清洗後無文字 → 清空
		IconURL:     opt.Null[string](),
		JoinMode:    opt.Of(domain.JoinModePassword),
		NewPassword: &hash1,
		Capacity:    opt.Of(int32(0)), // 0 → 無上限
		MinLevel:    opt.Null[int16](),
	}, 5, now.Add(2*time.Minute))
	require.NoError(t, err)
	s := g.Snapshot()
	require.Nil(t, s.DescriptionHTML)
	require.Nil(t, s.IconURL)
	require.Equal(t, domain.JoinModePassword, s.JoinMode)
	require.NotNil(t, s.PasswordHash)
	require.Equal(t, hash1, *s.PasswordHash)
	require.Nil(t, s.Capacity)
	require.Equal(t, int16(0), s.MinLevel)
	require.Equal(t, []domain.Event{domain.GuildUpdatedEvent{GuildID: gid}}, g.PullEvents())

	// 3. 維持 PASSWORD 省略密碼 → 沿用原密碼；若傳入不合理人數上限則回錯。
	err = g.Update(domain.UpdatePatch{
		Capacity: opt.Of(int32(4)),
	}, 5, now.Add(3*time.Minute))
	testkit.RequireCode(t, err, domain.ErrCapacityTooSmall.Code)
	require.Nil(t, g.Snapshot().Capacity)

	err = g.Update(domain.UpdatePatch{
		Name: opt.Of("改名公會"),
	}, 5, now.Add(4*time.Minute))
	require.NoError(t, err)
	require.Equal(t, "改名公會", g.Snapshot().Name)
	require.NotNil(t, g.Snapshot().PasswordHash)
	require.Equal(t, hash1, *g.Snapshot().PasswordHash)
	require.Len(t, g.PullEvents(), 1)

	// 4. 離開 PASSWORD → 清除密碼雜湊；若同時傳了新密碼應拒絕。
	hash2 := "bcrypt-hash-2"
	err = g.Update(domain.UpdatePatch{
		JoinMode:    opt.Of(domain.JoinModeApproval),
		NewPassword: &hash2,
	}, 5, now.Add(5*time.Minute))
	testkit.RequireCode(t, err, domain.ErrInvalid.Code)

	err = g.Update(domain.UpdatePatch{
		JoinMode: opt.Of(domain.JoinModeApproval),
	}, 5, now.Add(6*time.Minute))
	require.NoError(t, err)
	require.Equal(t, domain.JoinModeApproval, g.Snapshot().JoinMode)
	require.Nil(t, g.Snapshot().PasswordHash)
}
