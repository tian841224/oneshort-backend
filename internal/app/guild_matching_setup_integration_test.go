//go:build integration

// 用途：以實際 HTTP 路由、PostgreSQL 與並發交易驗證公會 BOSS 設定、個人配對偏好、
// 每週參與確認、配對候選總覽、離會／解散清理及查詢執行計畫。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type bossConfigResp struct {
	RaidTargetID   uuid.UUID            `json:"raid_target_id"`
	RaidTargetName string               `json:"raid_target_name"`
	MaxMembers     int16                `json:"max_members"`
	MinLevel       int16                `json:"min_level"`
	JobSlots       []domain.JobSlotRule `json:"job_slots"`
	Enabled        bool                 `json:"enabled"`
	UpdatedAt      time.Time            `json:"updated_at"`
}

type bossConfigListResp struct {
	Items      []bossConfigResp `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

type characterPreferenceResp struct {
	CharacterID       uuid.UUID   `json:"character_id"`
	CharacterName     string      `json:"character_name"`
	CharacterCode     *string     `json:"character_code"`
	JobClassID        int16       `json:"job_class_id"`
	Level             int16       `json:"level"`
	BossIDs           []uuid.UUID `json:"boss_ids"`
	TimeSlots         []int       `json:"time_slots"`
	AutoSchedule      bool        `json:"auto_schedule"`
	ConfirmedThisWeek bool        `json:"confirmed_this_week"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

type myPreferencesResp struct {
	CycleStart time.Time                 `json:"cycle_start"`
	CycleEnd   time.Time                 `json:"cycle_end"`
	Items      []characterPreferenceResp `json:"items"`
	NextCursor *string                   `json:"next_cursor"`
}

type matchCandidateResp struct {
	AccountID         uuid.UUID   `json:"account_id"`
	MemberRole        string      `json:"member_role"`
	CharacterID       uuid.UUID   `json:"character_id"`
	CharacterName     string      `json:"character_name"`
	CharacterCode     *string     `json:"character_code"`
	JobClassID        int16       `json:"job_class_id"`
	Level             int16       `json:"level"`
	BossIDs           []uuid.UUID `json:"boss_ids"`
	TimeSlots         []int       `json:"time_slots"`
	AutoSchedule      bool        `json:"auto_schedule"`
	ConfirmedThisWeek bool        `json:"confirmed_this_week"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

type matchCandidatesResp struct {
	CycleStart time.Time            `json:"cycle_start"`
	CycleEnd   time.Time            `json:"cycle_end"`
	Items      []matchCandidateResp `json:"items"`
	NextCursor *string              `json:"next_cursor"`
}

func (s identityServer) createSecondCharacter(t *testing.T, actor partyActor, code, name string, level int) uuid.UUID {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodPost, "/me/characters",
		fmt.Sprintf(`{"code":%q,"player_code":%q,"name":%q,"job_class_id":100,"level":%d}`, code, uuid.NewString()[:8], name, level), http.StatusCreated)
	var out struct {
		ID uuid.UUID `json:"id"`
	}
	r.decode(t, &out)
	return out.ID
}

func (s identityServer) raidTargetIDsByKind(t *testing.T, kind string) []string {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/catalog/raid-targets?kind="+kind, randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	var body struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	r.decode(t, &body)
	ids := make([]string, len(body.Items))
	for i, item := range body.Items {
		ids[i] = item.ID
	}
	return ids
}

func TestGuildMatchingSetup_AccessMatrix(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMSLEAD", 100)
	officer := s.member(t, "GMSOFF", 100)
	member := s.member(t, "GMSMEM", 100)
	outsider := s.member(t, "GMSOUT", 100)
	guest := s.guestActor(t)

	guildPath := s.membershipGuild(t, leader, `{"name":"配對測試公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, officer, guildPath, "{}", "JOINED")
	s.joinGuildAs(t, member, guildPath, "{}", "JOINED")
	s.membershipRequest(t, leader, http.MethodPatch, guildPath+"/members/"+s.membershipAccount(t, officer).String(), `{"role":"OFFICER"}`, http.StatusNoContent)

	cases := []struct {
		method       string
		suffix       string
		body         string
		memberStatus int
	}{
		{http.MethodGet, "/boss-configs", "", http.StatusOK},
		{http.MethodPut, "/boss-configs", `{"items":[]}`, http.StatusForbidden},
		{http.MethodGet, "/me/preferences", "", http.StatusOK},
		{http.MethodPut, "/me/preferences", `{"items":[]}`, http.StatusOK},
		{http.MethodGet, "/match-candidates", "", http.StatusForbidden},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.suffix, func(t *testing.T) {
			path := guildPath + tc.suffix

			r := s.membershipRequest(t, partyActor{}, tc.method, path, tc.body, http.StatusUnauthorized)
			require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)

			r = s.membershipRequest(t, guest, tc.method, path, tc.body, http.StatusForbidden)
			require.Equal(t, apperr.CodeAccessMemberRequired, problem(t, r).Code)

			r = s.membershipRequest(t, outsider, tc.method, path, tc.body, http.StatusNotFound)
			require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)

			r = s.membershipRequest(t, member, tc.method, path, tc.body, tc.memberStatus)
			if tc.memberStatus == http.StatusForbidden {
				require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
			}

			s.membershipRequest(t, officer, tc.method, path, tc.body, http.StatusOK)
			s.membershipRequest(t, leader, tc.method, path, tc.body, http.StatusOK)
		})
	}
}

func TestGuildBossConfigs_DiscordRequirement(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "MDLEAD", 120)
	officer := s.member(t, "MDOFF", 100)
	member := s.member(t, "MDMEM", 100)
	g := s.membershipGuild(t, leader, `{"name":"綁定測試","join_mode":"OPEN"}`)
	s.joinGuildAs(t, officer, g, "{}", "JOINED")
	s.joinGuildAs(t, member, g, "{}", "JOINED")
	s.membershipRequest(t, leader, http.MethodPatch, g+"/members/"+s.membershipAccount(t, officer).String(), `{"role":"OFFICER"}`, http.StatusNoContent)
	path := g + "/boss-configs"
	disabled := `{"require_discord":false,"items":[],"next_cursor":null}`
	enabled := `{"require_discord":true,"items":[],"next_cursor":null}`
	read := func(want string) {
		t.Helper()
		r := s.membershipRequest(t, member, http.MethodGet, path, "", http.StatusOK)
		require.JSONEq(t, want, string(r.body))
	}
	read(disabled)
	r := s.membershipRequest(t, officer, http.MethodPut, path, `{"require_discord":true,"items":[]}`, http.StatusOK)
	require.JSONEq(t, enabled, string(r.body))
	s.membershipRequest(t, leader, http.MethodPut, path, `{"items":[]}`, http.StatusOK)
	s.membershipRequest(t, member, http.MethodPut, path, `{"require_discord":false,"items":[]}`, http.StatusForbidden)
	s.membershipRequest(t, leader, http.MethodPut, path, `{"require_discord":null,"items":[]}`, http.StatusBadRequest)
	s.membershipRequest(t, leader, http.MethodPut, path, `{"require_discord":false,"items":[{"raid_target_id":"00000000-0000-0000-0000-000000000001","max_members":7,"min_level":30,"enabled":true}]}`, http.StatusBadRequest)
	read(enabled)
	s.membershipRequest(t, leader, http.MethodPut, path, `{"require_discord":false,"items":[]}`, http.StatusOK)
	read(disabled)
}

func TestGuildBossConfigs_ReplaceAndValidation(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GBCLEAD", 120)
	officer := s.member(t, "GBCOFF", 120)
	member := s.member(t, "GBCMEM", 120)
	guildPath := s.membershipGuild(t, leader, `{"name":"BOSS設定公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, officer, guildPath, "{}", "JOINED")
	s.joinGuildAs(t, member, guildPath, "{}", "JOINED")
	s.membershipRequest(t, leader, http.MethodPatch, guildPath+"/members/"+s.membershipAccount(t, officer).String(), `{"role":"OFFICER"}`, http.StatusNoContent)

	bossIDs := s.raidTargetIDsByKind(t, "BOSS")
	require.GreaterOrEqual(t, len(bossIDs), 3)
	groupIDs := s.raidTargetIDsByKind(t, "GROUP")
	require.NotEmpty(t, groupIDs)

	// 將第 3 個 BOSS 設為停用，確認不可用於設定。
	disabledBoss := bossIDs[2]
	_, err := s.pool.Exec(t.Context(), `UPDATE catalog.raid_targets SET is_enabled = false WHERE id = $1`, uuid.MustParse(disabledBoss))
	require.NoError(t, err)

	path := guildPath + "/boss-configs"
	r := s.membershipRequest(t, officer, http.MethodPut, path, fmt.Sprintf(`{
		"items":[
			{
				"raid_target_id":%q,
				"max_members":6,
				"min_level":100,
				"job_slots":[
					{"job_class_ids":[100,112],"count":1},
					{"job_class_ids":[212],"count":2,"max_count":5}
				],
				"enabled":true
			},
			{
				"raid_target_id":%q,
				"max_members":4,
				"min_level":50,
				"job_slots":[],
				"enabled":false
			}
		]
	}`, bossIDs[1], bossIDs[0]), http.StatusOK)
	var saved bossConfigListResp
	r.decode(t, &saved)
	require.Nil(t, saved.NextCursor)
	require.Len(t, saved.Items, 2)
	// 依 catalog sort_order 排序，bossIDs[0] 在前。
	require.Equal(t, bossIDs[0], saved.Items[0].RaidTargetID.String())
	require.False(t, saved.Items[0].Enabled)
	require.Empty(t, saved.Items[0].JobSlots)
	require.Equal(t, bossIDs[1], saved.Items[1].RaidTargetID.String())
	require.True(t, saved.Items[1].Enabled)
	require.Equal(t, []domain.JobSlotRule{
		{JobClassIDs: []int16{100, 112}, Count: 1, MaxCount: 1},
		{JobClassIDs: []int16{212}, Count: 2, MaxCount: 5},
	}, saved.Items[1].JobSlots)

	// 一般成員可以讀取已儲存的設定。
	r = s.membershipRequest(t, member, http.MethodGet, path, "", http.StatusOK)
	var memberRead bossConfigListResp
	r.decode(t, &memberRead)
	require.Equal(t, saved, memberRead)

	// 錯誤請求回 400 且不覆寫既有資料。
	badBodies := []struct {
		body string
		code string
	}{
		{`{}`, apperr.CodeRequestValidationFailed},
		{`{"items":null}`, apperr.CodeRequestValidationFailed},
		{fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true}]}`, groupIDs[0]), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true}]}`, disabledBoss), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":7,"min_level":1,"enabled":true}]}`, bossIDs[0]), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":6,"min_level":0,"enabled":true}]}`, bossIDs[0]), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":4,"min_level":1,"enabled":true,"job_slots":[{"job_class_ids":[100],"count":3},{"job_class_ids":[112],"count":2}]}]}`, bossIDs[0]), "GUILD_INVALID"},
	}
	for _, tc := range badBodies {
		r = s.membershipRequest(t, leader, http.MethodPut, path, tc.body, http.StatusBadRequest)
		require.Equal(t, tc.code, problem(t, r).Code)
	}
	r = s.membershipRequest(t, member, http.MethodGet, path, "", http.StatusOK)
	r.decode(t, &memberRead)
	require.Len(t, memberRead.Items, 2)

	// 整份取代剩單一目標，再清空。
	r = s.membershipRequest(t, leader, http.MethodPut, path, fmt.Sprintf(`{
		"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true}]
	}`, bossIDs[0]), http.StatusOK)
	r.decode(t, &saved)
	require.Len(t, saved.Items, 1)

	r = s.membershipRequest(t, leader, http.MethodPut, path, `{"items":[]}`, http.StatusOK)
	r.decode(t, &saved)
	require.Empty(t, saved.Items)
	require.Nil(t, saved.NextCursor)
}

func TestGuildPreferences_LifecycleMergeAndCycleRollover(t *testing.T) {
	s := newIdentityServer(t)
	// 將假時鐘固定在 2026-12-17 08:00+08:00（週四），目標週期應為 2026-12-21 00:00+08:00。
	s.clk.Set(time.Date(2026, 12, 17, 8, 0, 0, 0, gamecalendar.Location))
	wantCycle := gamecalendar.NextCycle(s.clk.Now())

	leader := s.member(t, "GPLEAD", 120)
	member := s.member(t, "GPMEM1", 100)
	char2 := s.createSecondCharacter(t, member, "GPMEM2", "分身二", 90)
	other := s.member(t, "GPOTH", 100)

	guildPath := s.membershipGuild(t, leader, `{"name":"偏好測試公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, guildPath, "{}", "JOINED")

	bossIDs := s.raidTargetIDsByKind(t, "BOSS")
	require.GreaterOrEqual(t, len(bossIDs), 3)
	b1, b2, b3 := bossIDs[0], bossIDs[1], bossIDs[2]
	s.membershipRequest(t, leader, http.MethodPut, guildPath+"/boss-configs", fmt.Sprintf(`{
		"items":[
			{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true},
			{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true},
			{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":false}
		]
	}`, b1, b2, b3), http.StatusOK)

	prefPath := guildPath + "/me/preferences"
	// 同一角色在請求中重複出現時，合併偏好並保留 BOSS 順序，時段去重後排序。
	// 省略 auto_schedule 時沿用同一角色先前的設定，首次設定的角色預設啟用。
	r := s.membershipRequest(t, member, http.MethodPut, prefPath, fmt.Sprintf(`{
		"items":[
			{"character_id":%q,"boss_ids":[%q,%q],"time_slots":[48,0],"auto_schedule":false,"confirmed_this_week":true},
			{"character_id":%q,"boss_ids":[%q],"time_slots":[12]},
			{"character_id":%q,"boss_ids":[%q],"time_slots":[335,0]}
		]
	}`, member.characterID, b2, b1, char2, b1, member.characterID, b1), http.StatusOK)
	var prefs myPreferencesResp
	r.decode(t, &prefs)
	require.True(t, prefs.CycleStart.Equal(wantCycle.Start))
	require.True(t, prefs.CycleEnd.Equal(wantCycle.DisplayEnd()))
	require.Len(t, prefs.Items, 2)
	require.Equal(t, member.characterID, prefs.Items[0].CharacterID)
	require.Equal(t, []uuid.UUID{uuid.MustParse(b2), uuid.MustParse(b1)}, prefs.Items[0].BossIDs)
	require.Equal(t, []int{0, 48, 335}, prefs.Items[0].TimeSlots)
	require.False(t, prefs.Items[0].AutoSchedule)
	require.True(t, prefs.Items[0].ConfirmedThisWeek)
	require.Equal(t, char2, prefs.Items[1].CharacterID)
	require.True(t, prefs.Items[1].AutoSchedule)
	require.False(t, prefs.Items[1].ConfirmedThisWeek)

	// 省略 auto_schedule 與 confirmed_this_week 時，既有角色維持原狀。
	r = s.membershipRequest(t, member, http.MethodPut, prefPath, fmt.Sprintf(`{
		"items":[
			{"character_id":%q,"boss_ids":[%q],"time_slots":[10]},
			{"character_id":%q,"boss_ids":[%q],"time_slots":[12],"confirmed_this_week":true}
		]
	}`, member.characterID, b1, char2, b1), http.StatusOK)
	r.decode(t, &prefs)
	require.Nil(t, prefs.NextCursor)
	require.False(t, prefs.Items[0].AutoSchedule)
	require.True(t, prefs.Items[0].ConfirmedThisWeek)
	require.True(t, prefs.Items[1].ConfirmedThisWeek)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_weekly_participations")

	// 明確傳入 confirmed_this_week=false 應取消既有確認並刪除資料庫確認列，同時保留偏好設定與未修改角色的確認。
	r = s.membershipRequest(t, member, http.MethodPut, prefPath, fmt.Sprintf(`{
		"items":[
			{"character_id":%q,"boss_ids":[%q],"time_slots":[10],"confirmed_this_week":false},
			{"character_id":%q,"boss_ids":[%q],"time_slots":[12]}
		]
	}`, member.characterID, b1, char2, b1), http.StatusOK)
	require.Contains(t, string(r.body), `"next_cursor":null`)
	r.decode(t, &prefs)
	require.Nil(t, prefs.NextCursor)
	require.False(t, prefs.Items[0].ConfirmedThisWeek)
	require.True(t, prefs.Items[1].ConfirmedThisWeek)
	require.Equal(t, []int{10}, prefs.Items[0].TimeSlots)
	require.Equal(t, []int{12}, prefs.Items[1].TimeSlots)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_weekly_participations")
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_member_preferences")

	// 各種非法輸入拒絕且不破壞既有資料。
	for _, tc := range []struct {
		body string
		code string
	}{
		{`{}`, apperr.CodeRequestValidationFailed},
		{`{"items":null}`, apperr.CodeRequestValidationFailed},
		{fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[],"time_slots":[0]}]}`, member.characterID), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[]}]}`, member.characterID, b1), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[0]}]}`, member.characterID, b3), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[0],"auto_schedule":null}]}`, member.characterID, b1), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[0],"confirmed_this_week":null}]}`, member.characterID, b1), "GUILD_INVALID"},
		{fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[0]}]}`, other.characterID, b1), "GUILD_INVALID"},
	} {
		r = s.membershipRequest(t, member, http.MethodPut, prefPath, tc.body, http.StatusBadRequest)
		require.Equal(t, tc.code, problem(t, r).Code)
	}

	// 停用角色的偏好暫時隱藏。編輯其他角色時仍須保留，重新啟用後再顯示。
	s.membershipRequest(t, member, http.MethodDelete, "/me/characters/"+char2.String(), "", http.StatusNoContent)
	r = s.membershipRequest(t, member, http.MethodGet, prefPath, "", http.StatusOK)
	r.decode(t, &prefs)
	require.Len(t, prefs.Items, 1)
	require.Equal(t, member.characterID, prefs.Items[0].CharacterID)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_member_preferences")

	s.membershipRequest(t, member, http.MethodPut, prefPath, fmt.Sprintf(`{
		"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[15]}]
	}`, member.characterID, b2), http.StatusOK)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_member_preferences")

	s.membershipRequest(t, member, http.MethodPatch, "/me/characters/"+char2.String(), `{"is_active":true,"player_code":"GUILD002"}`, http.StatusOK)
	r = s.membershipRequest(t, member, http.MethodGet, prefPath, "", http.StatusOK)
	r.decode(t, &prefs)
	require.Len(t, prefs.Items, 2)

	// 跨過週一 00:00+08:00 後進入新週期，先前的 confirmed_this_week 自動變為 false。
	s.clk.Set(wantCycle.Start)
	nextCycle := gamecalendar.NextCycle(s.clk.Now())
	r = s.membershipRequest(t, member, http.MethodGet, prefPath, "", http.StatusOK)
	r.decode(t, &prefs)
	require.True(t, prefs.CycleStart.Equal(nextCycle.Start))
	require.False(t, prefs.Items[0].ConfirmedThisWeek)
	require.False(t, prefs.Items[1].ConfirmedThisWeek)

	// 送空清單清除本人所有啟用角色偏好與確認。
	r = s.membershipRequest(t, member, http.MethodPut, prefPath, `{"items":[]}`, http.StatusOK)
	r.decode(t, &prefs)
	require.Empty(t, prefs.Items)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_member_preferences")
}

func TestGuildPreferences_LeaveKickAndDisbandClearParticipations(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GPLKLD", 100)
	member := s.member(t, "GPLKM1", 100)
	memberID := s.membershipAccount(t, member)
	guildPath := s.membershipGuild(t, leader, `{"name":"離會清理公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, guildPath, "{}", "JOINED")

	bossID := s.raidTargetIDsByKind(t, "BOSS")[0]
	s.membershipRequest(t, leader, http.MethodPut, guildPath+"/boss-configs", fmt.Sprintf(`{
		"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true}]
	}`, bossID), http.StatusOK)
	prefBody := fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[1,2],"confirmed_this_week":true}]}`, member.characterID, bossID)
	s.membershipRequest(t, member, http.MethodPut, guildPath+"/me/preferences", prefBody, http.StatusOK)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_weekly_participations")

	// 離會後刪除週期確認，但保留偏好。
	s.membershipRequest(t, member, http.MethodDelete, guildPath+"/members/me", "", http.StatusNoContent)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_weekly_participations")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_member_preferences")

	// 重加公會後讀回原有偏好，但本週期確認已失效（false）。
	s.joinGuildAs(t, member, guildPath, "{}", "JOINED")
	r := s.membershipRequest(t, member, http.MethodGet, guildPath+"/me/preferences", "", http.StatusOK)
	var prefs myPreferencesResp
	r.decode(t, &prefs)
	require.Len(t, prefs.Items, 1)
	require.Equal(t, []int{1, 2}, prefs.Items[0].TimeSlots)
	require.False(t, prefs.Items[0].ConfirmedThisWeek)

	// 再次確認後被踢出，同樣只刪週期確認、保留偏好。
	s.membershipRequest(t, member, http.MethodPut, guildPath+"/me/preferences", prefBody, http.StatusOK)
	s.membershipRequest(t, leader, http.MethodDelete, guildPath+"/members/"+memberID.String(), "", http.StatusNoContent)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_weekly_participations")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_member_preferences")

	// 解散公會時清空該公會所有週期確認。
	s.joinGuildAs(t, member, guildPath, "{}", "JOINED")
	s.membershipRequest(t, member, http.MethodPut, guildPath+"/me/preferences", prefBody, http.StatusOK)
	s.membershipRequest(t, leader, http.MethodDelete, guildPath, "", http.StatusNoContent)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_weekly_participations")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_member_preferences")
}

func TestGuildMatchCandidates_FilterAndExclusion(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMCLD", 120)
	m1 := s.member(t, "GMCM1", 100)
	m1Alt := s.createSecondCharacter(t, m1, "GMCM1B", "分身", 80)
	m2 := s.member(t, "GMCM2", 110)
	m3 := s.member(t, "GMCM3", 90)
	m3ID := s.membershipAccount(t, m3)

	guildPath := s.membershipGuild(t, leader, `{"name":"候選名單公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, m1, guildPath, "{}", "JOINED")
	s.joinGuildAs(t, m2, guildPath, "{}", "JOINED")
	s.joinGuildAs(t, m3, guildPath, "{}", "JOINED")

	bossIDs := s.raidTargetIDsByKind(t, "BOSS")
	b1, b2 := bossIDs[0], bossIDs[1]
	s.membershipRequest(t, leader, http.MethodPut, guildPath+"/boss-configs", fmt.Sprintf(`{
		"items":[
			{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true},
			{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true}
		]
	}`, b1, b2), http.StatusOK)

	s.membershipRequest(t, m1, http.MethodPut, guildPath+"/me/preferences", fmt.Sprintf(`{
		"items":[
			{"character_id":%q,"boss_ids":[%q],"time_slots":[5],"confirmed_this_week":true},
			{"character_id":%q,"boss_ids":[%q],"time_slots":[6]}
		]
	}`, m1.characterID, b1, m1Alt, b2), http.StatusOK)
	s.membershipRequest(t, m2, http.MethodPut, guildPath+"/me/preferences", fmt.Sprintf(`{
		"items":[{"character_id":%q,"boss_ids":[%q,%q],"time_slots":[10]}]
	}`, m2.characterID, b2, b1), http.StatusOK)
	s.membershipRequest(t, m3, http.MethodPut, guildPath+"/me/preferences", fmt.Sprintf(`{
		"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[11]}]
	}`, m3.characterID, b1), http.StatusOK)

	// 停用 m1Alt 並踢出 m3，兩者均不應出現在候選總覽中。
	s.membershipRequest(t, m1, http.MethodDelete, "/me/characters/"+m1Alt.String(), "", http.StatusNoContent)
	s.membershipRequest(t, leader, http.MethodDelete, guildPath+"/members/"+m3ID.String(), "", http.StatusNoContent)

	r := s.membershipRequest(t, leader, http.MethodGet, guildPath+"/match-candidates", "", http.StatusOK)
	var all matchCandidatesResp
	r.decode(t, &all)
	require.Nil(t, all.NextCursor)
	require.Len(t, all.Items, 2)

	r = s.membershipRequest(t, leader, http.MethodGet, guildPath+"/match-candidates?boss_id="+b2, "", http.StatusOK)
	var onlyB2 matchCandidatesResp
	r.decode(t, &onlyB2)
	require.Len(t, onlyB2.Items, 1)
	require.Equal(t, m2.characterID, onlyB2.Items[0].CharacterID)

	r = s.membershipRequest(t, leader, http.MethodGet, guildPath+"/match-candidates?boss_id=not-a-uuid", "", http.StatusBadRequest)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
}

func TestGuildMatchingSetup_Concurrency(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMCCLD", 120)
	member := s.member(t, "GMCCMB", 100)
	memberID := s.membershipAccount(t, member)
	guildPath := s.membershipGuild(t, leader, `{"name":"並發公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, guildPath, "{}", "JOINED")

	bossID := s.raidTargetIDsByKind(t, "BOSS")[0]
	s.membershipRequest(t, leader, http.MethodPut, guildPath+"/boss-configs", fmt.Sprintf(`{
		"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true}]
	}`, bossID), http.StatusOK)

	// 並發執行「成員設定偏好」與「幹部停用該 BOSS」：不應死鎖；停用先提交時偏好回 400。
	errs := testkit.RunConcurrently(2, func(i int) error {
		if i == 0 {
			r, _ := s.send(t, http.MethodPut, guildPath+"/boss-configs", randomIP(), leader.token,
				fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":false}]}`, bossID))
			if r.status != http.StatusOK {
				return fmt.Errorf("boss-configs status %d: %s", r.status, r.body)
			}
			return nil
		}
		r, _ := s.send(t, http.MethodPut, guildPath+"/me/preferences", randomIP(), member.token,
			fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[1],"confirmed_this_week":true}]}`, member.characterID, bossID))
		if r.status != http.StatusOK && r.status != http.StatusBadRequest {
			return fmt.Errorf("preferences status %d: %s", r.status, r.body)
		}
		return nil
	})
	for _, err := range errs {
		require.NoError(t, err)
	}

	// 重新啟用 BOSS 後並發「確認參加」與「踢出成員」：踢出後不得殘留孤兒確認。
	s.membershipRequest(t, leader, http.MethodPut, guildPath+"/boss-configs", fmt.Sprintf(`{
		"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true}]
	}`, bossID), http.StatusOK)

	errs = testkit.RunConcurrently(2, func(i int) error {
		if i == 0 {
			r, _ := s.send(t, http.MethodDelete, guildPath+"/members/"+memberID.String(), randomIP(), leader.token, "")
			if r.status != http.StatusNoContent {
				return fmt.Errorf("kick status %d: %s", r.status, r.body)
			}
			return nil
		}
		r, _ := s.send(t, http.MethodPut, guildPath+"/me/preferences", randomIP(), member.token,
			fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[1],"confirmed_this_week":true}]}`, member.characterID, bossID))
		if r.status != http.StatusOK && r.status != http.StatusNotFound {
			return fmt.Errorf("preferences during kick status %d: %s", r.status, r.body)
		}
		return nil
	})
	for _, err := range errs {
		require.NoError(t, err)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_weekly_participations")
}

func TestGuildMatchingSetup_QueryPlans(t *testing.T) {
	s := newIdentityServer(t)
	ctx := t.Context()
	leader := s.member(t, "GEXPLD", 120)
	leaderAcc := s.membershipAccount(t, leader)
	guildPath := s.membershipGuild(t, leader, `{"name":"計畫測試公會","join_mode":"OPEN"}`)
	guildID := uuid.MustParse(strings.TrimPrefix(guildPath, "/guilds/"))

	bossIDs := s.raidTargetIDsByKind(t, "BOSS")
	bossID := uuid.MustParse(bossIDs[0])
	now := s.clk.Now().UTC()
	cycle := gamecalendar.NextCycle(now).Start
	bits, ok := gamecalendar.EncodeBitString([]int{0, 10})
	require.True(t, ok)

	// 批次建立大量其他公會、BOSS 設定、角色與偏好資料，驗證查詢走主鍵／索引而非全表掃描。
	_, err := s.pool.Exec(ctx, `
		WITH g AS (
			INSERT INTO guild.guilds (id, name, join_mode, min_level, is_active, created_at, updated_at)
			SELECT gen_random_uuid(), '公會' || i, 'OPEN', 0, true, $1, $1
			FROM generate_series(1, 2500) AS s(i)
			RETURNING id
		),
		bc AS (
			INSERT INTO guild.guild_boss_configs (guild_id, raid_target_id, max_members, min_level, job_slots, enabled, updated_at)
			SELECT g.id, $2, 6, 1, '[]', true, $1
			FROM g
		),
		acc AS (
			INSERT INTO identity.accounts (id, kind, created_at)
			SELECT gen_random_uuid(), 'MEMBER', $1
			FROM generate_series(1, 2500)
			RETURNING id
		),
		ch AS (
			INSERT INTO identity.characters (id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at)
			SELECT gen_random_uuid(), acc.id, NULL, '測試角', 100, 100, true, $1, $1
			FROM acc
			RETURNING id
		)
		INSERT INTO guild.guild_member_preferences (guild_id, character_id, boss_ids, time_slots, auto_schedule, updated_at)
		SELECT g.id, ch.id, ARRAY[$2::uuid], $3::text::bit(336), true, $1
		FROM (SELECT id, row_number() OVER () AS rn FROM g) AS g
		JOIN (SELECT id, row_number() OVER () AS rn FROM ch) AS ch ON ch.rn = g.rn
	`, now, bossID, bits)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `INSERT INTO guild.guild_boss_configs (guild_id, raid_target_id, max_members, min_level, job_slots, enabled, updated_at)
		VALUES ($1, $2, 6, 1, '[]', true, $3)`, guildID, bossID, now)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `INSERT INTO guild.guild_member_preferences (guild_id, character_id, boss_ids, time_slots, auto_schedule, updated_at)
		VALUES ($1, $2, $3::uuid[], $4::text::bit(336), true, $5)`, guildID, leader.characterID, []uuid.UUID{bossID}, bits, now)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `ANALYZE`)
	require.NoError(t, err)

	explain := func(query string, args ...any) string {
		rows, err := s.pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
		require.NoError(t, err)
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			lines = append(lines, line)
		}
		require.NoError(t, rows.Err())
		return strings.Join(lines, "\n")
	}

	bossPlan := explain(`
		SELECT bc.guild_id, bc.raid_target_id, rt.name, bc.max_members, bc.min_level, bc.job_slots, bc.enabled, bc.updated_at
		FROM guild.guild_boss_configs AS bc
		JOIN catalog.raid_targets_v AS rt ON rt.id = bc.raid_target_id
		WHERE bc.guild_id = $1
		ORDER BY rt.sort_order ASC, bc.raid_target_id ASC`, guildID)
	require.Contains(t, bossPlan, "guild_boss_configs_pk")
	require.NotContains(t, bossPlan, "Seq Scan on guild_boss_configs")

	prefPlan := explain(`
		SELECT p.character_id
		FROM guild.guild_member_preferences AS p
		JOIN identity.character_profiles_v AS c ON c.id = p.character_id
		LEFT JOIN guild.guild_weekly_participations AS wp
			ON wp.guild_id = p.guild_id AND wp.character_id = p.character_id AND wp.cycle_start = $1::timestamptz
		WHERE p.guild_id = $2 AND c.account_id = $3 AND c.deleted_at IS NULL`, cycle, guildID, leaderAcc)
	require.NotContains(t, prefPlan, "Seq Scan on guild_member_preferences")

	candPlan := explain(`
		SELECT p.character_id
		FROM guild.guild_member_preferences AS p
		JOIN identity.character_profiles_v AS c ON c.id = p.character_id
		JOIN guild.active_members_v AS gm ON gm.guild_id = p.guild_id AND gm.account_id = c.account_id
		LEFT JOIN guild.guild_weekly_participations AS wp
			ON wp.guild_id = p.guild_id AND wp.character_id = p.character_id AND wp.cycle_start = $1::timestamptz
		WHERE p.guild_id = $2 AND c.deleted_at IS NULL AND ($3::uuid IS NULL OR $3::uuid = ANY(p.boss_ids))`,
		cycle, guildID, bossID)
	require.NotContains(t, candPlan, "Seq Scan on guild_member_preferences")
}
