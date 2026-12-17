//go:build integration

// 用途：驗證一般與快速隊伍加入方式三選一的建立、局部編輯、切換與隱藏獨立性。
package app_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPartyJoinMode_CreateRejectsPasswordAndApproval(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "JMLDR01", 80)
	guildID := s.partyReadGuild(t, leader)
	future := fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))

	cases := []struct {
		name   string
		extras []string
	}{
		{"一般公開即時", []string{`"requires_password":true`, `"password":"1234"`, `"requires_approval":true`}},
		{"一般公開預約", []string{future, `"requires_password":true`, `"password":"1234"`, `"requires_approval":true`}},
		{"公會即時", []string{`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID), `"requires_password":true`, `"password":"1234"`, `"requires_approval":true`}},
		{"公會預約", []string{`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID), future, `"requires_password":true`, `"password":"1234"`, `"requires_approval":true`}},
		{"快速房", []string{`"kind":"QUICK"`, `"requires_password":true`, `"password":"1234"`, `"requires_approval":true`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, r := s.createParty(t, leader, createBody(leader.characterID, raid, tc.extras...), http.StatusBadRequest)
			p := problem(t, r)
			require.Equal(t, "PARTY_INVALID", p.Code)
			require.Len(t, p.Errors, 1)
			require.Equal(t, "requires_approval", p.Errors[0].Field)
		})
	}
}

func TestPartyJoinMode_PatchConflictsPreserveStateAndTransitionsAreAtomic(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "JMLDR02", 80)
	visitor := s.member(t, "JMVIS02", 60)

	// 1. 一般密碼房：看房者以密碼進房取得隊聊與檢視授權。
	p, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"oldpw"`), http.StatusCreated)
	path := "/parties/" + p.ID.String()

	grant, _ := s.send(t, http.MethodPost, path+"/password-checks", randomIP(), visitor.token, `{"password":"oldpw"}`)
	require.Equal(t, http.StatusNoContent, grant.status)
	enter, _ := s.send(t, http.MethodPut, path+"/visitors/me", randomIP(), visitor.token,
		fmt.Sprintf(`{"character_id":%q,"password":"oldpw"}`, visitor.characterID))
	require.Equal(t, http.StatusNoContent, enter.status, string(enter.body))
	msgRes, _ := s.send(t, http.MethodGet, path+"/messages", randomIP(), visitor.token, "")
	require.Equal(t, http.StatusOK, msgRes.status, string(msgRes.body))

	// 只改標題保留原密碼與看房資格。
	s.patchParty(t, leader, p.ID, `{"title":"只改標題"}`, http.StatusOK)
	afterTitle := s.partyDetail(t, leader, p.ID)
	require.Equal(t, int64(2), afterTitle.Revision)
	require.Equal(t, "oldpw", *afterTitle.Password)

	// 只送 requires_approval:true 必須拒絕且不變更密碼、版本、檢視授權或看房隊聊。
	conflict := s.patchParty(t, leader, p.ID, `{"requires_approval":true}`, http.StatusBadRequest)
	require.Equal(t, "PARTY_INVALID", problem(t, conflict).Code)
	require.Equal(t, "requires_approval", problem(t, conflict).Errors[0].Field)
	unchanged := s.partyDetail(t, leader, p.ID)
	require.Equal(t, int64(2), unchanged.Revision)
	require.Equal(t, "oldpw", *unchanged.Password)
	msgRes, _ = s.send(t, http.MethodGet, path+"/messages", randomIP(), visitor.token, "")
	require.Equal(t, http.StatusOK, msgRes.status)

	// 密碼切審核必須明確同時關閉密碼，一次完成並收回密碼授權與看房隊聊。
	s.patchParty(t, leader, p.ID, `{"requires_password":false,"requires_approval":true}`, http.StatusOK)
	asApproval := s.partyDetail(t, leader, p.ID)
	require.Equal(t, int64(3), asApproval.Revision)
	require.Nil(t, asApproval.Password)
	msgRes, _ = s.send(t, http.MethodGet, path+"/messages", randomIP(), visitor.token, "")
	require.Equal(t, http.StatusNotFound, msgRes.status, "切為審核房後看房者不得再讀隊聊")

	// 2. 審核房有待審申請時，只送 requires_password:true 必須拒絕且不取消待審。
	app, _ := s.apply(t, visitor, p.ID, "", http.StatusCreated)
	conflict = s.patchParty(t, leader, p.ID, `{"requires_password":true,"password":"newpw"}`, http.StatusBadRequest)
	require.Equal(t, "PARTY_INVALID", problem(t, conflict).Code)
	require.Equal(t, "requires_approval", problem(t, conflict).Errors[0].Field)
	st, _ := s.applicationStatus(t, app.ID)
	require.Equal(t, "PENDING", st)
	require.Equal(t, int64(3), s.partyDetail(t, leader, p.ID).Revision)

	// 審核切密碼：同一個 PATCH 關閉審核並設密碼，取消待審、移除看房並更新版本與公開預覽。
	s.patchParty(t, leader, p.ID, `{"requires_approval":false,"requires_password":true,"password":"newpw"}`, http.StatusOK)
	st, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", st)
	require.Equal(t, "SETTINGS_CHANGED", *reason)
	require.Equal(t, int64(4), s.partyDetail(t, leader, p.ID).Revision)
	denied, _ := s.send(t, http.MethodGet, path, randomIP(), visitor.token, "")
	require.Equal(t, http.StatusForbidden, denied.status)

	// 密碼切開放：清除密碼並讓檢視者不需密碼即可查看詳情。
	s.patchParty(t, leader, p.ID, `{"requires_password":false}`, http.StatusOK)
	openDetail := s.partyDetail(t, visitor, p.ID)
	require.Equal(t, int64(5), openDetail.Revision)
	require.Nil(t, openDetail.Password)
}

func TestPartyJoinMode_HiddenIsIndependentAndRevokesVisitorChat(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "JMLDR03", 80)
	visitor := s.member(t, "JMVIS03", 60)

	p, _ := s.createParty(t, leader, createBody(leader.characterID, raid), http.StatusCreated)
	path := "/parties/" + p.ID.String()

	enter, _ := s.send(t, http.MethodPut, path+"/visitors/me", randomIP(), visitor.token,
		fmt.Sprintf(`{"character_id":%q}`, visitor.characterID))
	require.Equal(t, http.StatusNoContent, enter.status)
	msgRes, _ := s.send(t, http.MethodGet, path+"/messages", randomIP(), visitor.token, "")
	require.Equal(t, http.StatusOK, msgRes.status)

	// 隱藏開放房：未入隊看房者失去隊聊與可見性（回 404），隱藏與密碼獨立。
	s.patchParty(t, leader, p.ID, `{"hidden":true}`, http.StatusOK)
	hiddenDetail, _ := s.send(t, http.MethodGet, path, randomIP(), visitor.token, "")
	require.Equal(t, http.StatusNotFound, hiddenDetail.status)
	hiddenMsg, _ := s.send(t, http.MethodGet, path+"/messages", randomIP(), visitor.token, "")
	require.Equal(t, http.StatusNotFound, hiddenMsg.status)
}
