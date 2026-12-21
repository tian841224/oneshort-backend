//go:build integration

// 用途：透過 HTTP 驗證快速隊伍的看房、入隊與密碼變更對同帳號角色的影響。

package app_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func (s identityServer) visitorCaseJoin(t *testing.T, a partyActor, id uuid.UUID, password string, want int) result {
	t.Helper()
	extra := ""
	if password != "" {
		extra = fmt.Sprintf(`,"password":%q`, password)
	}
	body := fmt.Sprintf(`{"character_id":%q%s}`, a.characterID, extra)
	r, _ := s.send(t, http.MethodPost, "/parties/"+id.String()+"/members", randomIP(), a.token, body)
	require.Equal(t, want, r.status, string(r.body))
	return r
}

func TestPartyVisitorPassword_ApprovalIsExclusive(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VEXHEAD", 80)
	player := s.member(t, "VEXMAIN", 60)
	raid := s.firstRaidTargetID(t)
	rejected := func(r result) {
		t.Helper()
		p := problem(t, r)
		require.Equal(t, "PARTY_INVALID", p.Code)
		require.Len(t, p.Errors, 1)
		require.Equal(t, "requires_approval", p.Errors[0].Field)
	}

	_, invalid := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`,
		`"requires_password":true`, `"password":"room"`, `"requires_approval":true`), http.StatusBadRequest)
	rejected(invalid)

	// 審核房不能再加密碼。儲存失敗後申請仍待審，取消後可直接回到看房狀態。
	room := s.approvalParty(t, leader, raid, `"kind":"QUICK"`)
	app, _ := s.apply(t, player, room.ID, "", http.StatusCreated)
	rejected(s.patchParty(t, leader, room.ID, `{"requires_password":true,"password":"room"}`, http.StatusBadRequest))
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.HasPendingApplication)
	cancel, _ := s.send(t, http.MethodDelete, "/parties/"+room.ID.String()+"/applications/"+app.ID.String(), randomIP(), player.token, "")
	require.Equal(t, http.StatusNoContent, cancel.status, string(cancel.body))
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)

	approved, _ := s.apply(t, player, room.ID, "", http.StatusCreated)
	s.review(t, leader, room.ID, approved.ID, "accept", http.StatusOK)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsMember)
	s.removePartyMember(t, room.ID, player, "me?all=true", http.StatusNoContent)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	s.requireChatDenied(t, player, room.ID)

	// 一次切換為密碼房後，單獨開啟審核也必須被拒絕，原本的看房驗證仍有效。
	s.patchParty(t, leader, room.ID, `{"requires_approval":false,"requires_password":true,"password":"room"}`, http.StatusOK)
	s.enterQuick(t, player, room.ID, "room", http.StatusNoContent)
	rejected(s.patchParty(t, leader, room.ID, `{"requires_approval":true}`, http.StatusBadRequest))
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	s.visitorCaseJoin(t, player, room.ID, "", http.StatusNoContent)
	s.removePartyMember(t, room.ID, player, "me?all=true", http.StatusNoContent)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
}

func TestPartyVisitorPassword_SwitchFromApproval(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VSWHEAD", 80)
	member := s.member(t, "VSWMEM", 60)
	applicant := s.member(t, "VSWAPPL", 60)
	room := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{},{}]`)
	approved, _ := s.apply(t, member, room.ID, "", http.StatusCreated)
	s.review(t, leader, room.ID, approved.ID, "accept", http.StatusOK)
	before := s.partyDetail(t, member, room.ID)
	require.NotNil(t, before.Slots[1].Member)
	require.Equal(t, member.characterID, before.Slots[1].Member.Character.ID)
	pending, _ := s.apply(t, applicant, room.ID, "", http.StatusCreated)
	require.True(t, s.partyDetail(t, applicant, room.ID).Viewer.HasPendingApplication)

	s.patchParty(t, leader, room.ID, `{"requires_approval":false,"requires_password":true,"password":"new"}`, http.StatusOK)
	status, reason := s.applicationStatus(t, pending.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "SETTINGS_CHANGED", *reason)
	require.Contains(t, s.notificationTypes(t, applicant), "party.application_auto_cancelled")
	after := s.partyDetail(t, member, room.ID)
	require.True(t, after.Viewer.IsMember)
	require.Equal(t, before.Slots[1].Member, after.Slots[1].Member)

	s.removePartyMember(t, room.ID, member, "me?all=true", http.StatusNoContent)
	for _, player := range []partyActor{applicant, member} {
		r := s.enterQuick(t, player, room.ID, "", http.StatusForbidden)
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, r).Code)
		s.enterQuick(t, player, room.ID, "new", http.StatusNoContent)
		require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	}
}

func TestPartyVisitorPassword_SharedWithinAccountAndRoom(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VPHEAD", 80)
	player := s.member(t, "VPMAIN", 60)
	alt := s.leaveAlt(t, player, "VPALT")
	other := s.member(t, "VPOTHER", 65)
	stranger := s.member(t, "VPSTRG", 65)
	raid := s.firstRaidTargetID(t)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"kind":"QUICK"`, `"slots":[{},{},{}]`, `"requires_password":true`, `"password":"pass"`, `"channel":"11"`), 201)

	// 限時檢視授權不解鎖看房資格；另一個帳號驗證進房後也不會替其他未驗證帳號解鎖看房或直進。
	r, _ := s.send(t, http.MethodPost, "/parties/"+room.ID.String()+"/password-checks", randomIP(), other.token, `{"password":"pass"}`)
	require.Equal(t, 204, r.status, string(r.body))
	require.False(t, s.partyDetail(t, other, room.ID).Viewer.IsVisitor)
	s.enterQuick(t, player, room.ID, "pass", 204)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, other, room.ID, "", 403)).Code)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, stranger, room.ID, "", 403)).Code)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.visitorCaseJoin(t, stranger, room.ID, "", 403)).Code)

	detail := s.partyDetail(t, alt, room.ID)
	require.True(t, detail.Viewer.IsVisitor)
	require.False(t, detail.Viewer.IsMember)
	require.Nil(t, detail.Channel)
	require.Nil(t, detail.Password)

	second, _ := s.createParty(t, other, createBody(other.characterID, raid,
		`"kind":"QUICK"`, `"requires_password":true`, `"password":"pass"`), 201)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, alt, second.ID, "", 403)).Code)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.visitorCaseJoin(t, alt, second.ID, "", 403)).Code)

	// 主角色加入後，尚未進房的分身也能直接加入。
	s.visitorCaseJoin(t, player, room.ID, "", 204)
	s.visitorCaseJoin(t, alt, room.ID, "", 204)
	joined := s.partyDetail(t, player, room.ID)
	require.True(t, joined.Viewer.IsMember)
	require.False(t, joined.Viewer.IsVisitor)
	require.NotNil(t, joined.Slots[2].Member)
	require.Equal(t, alt.characterID, joined.Slots[2].Member.Character.ID)
	s.removePartyMember(t, room.ID, player, "me?all=true", 204)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	s.enterQuick(t, s.leaveAlt(t, player, "VPALT2"), room.ID, "", 204)
}

func TestPartyVisitorPassword_NewAndChangedPasswordInvalidateVisits(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VNHEAD", 80)
	player := s.member(t, "VNMAIN", 60)
	alt := s.leaveAlt(t, player, "VNALT")
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), 201)
	s.enterQuick(t, player, room.ID, "", 204)
	for _, change := range []struct{ patch, password string }{
		{`{"requires_password":true,"password":"first"}`, "first"},
		{`{"password":"second"}`, "second"},
	} {
		s.patchParty(t, leader, room.ID, change.patch, 200)
		r, _ := s.send(t, http.MethodGet, "/parties/"+room.ID.String(), randomIP(), player.token, "")
		require.Equal(t, 403, r.status, string(r.body))
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, r).Code)
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, alt, room.ID, "", 403)).Code)
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.visitorCaseJoin(t, player, room.ID, "", 403)).Code)
		s.enterQuick(t, player, room.ID, change.password, 204)
		s.enterQuick(t, alt, room.ID, "", 204)
	}
}

func TestPartyVisitorPassword_DirectJoinAndVoluntaryLeave(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VLHEAD", 80)
	player := s.member(t, "VLMAIN", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"requires_password":true`, `"password":"old"`), 201)
	s.visitorCaseJoin(t, player, room.ID, "old", 204)
	s.removePartyMember(t, room.ID, player, "me?character_id="+player.characterID.String(), 204)
	left := s.partyDetail(t, player, room.ID)
	require.True(t, left.Viewer.IsVisitor)
	require.False(t, left.Viewer.IsMember)
	s.visitorCaseJoin(t, player, room.ID, "", 204)

	// 改密碼保留現任成員，離隊時不能把舊密碼的驗證套到新密碼。
	s.patchParty(t, leader, room.ID, `{"password":"new"}`, 200)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsMember)
	s.removePartyMember(t, room.ID, player, "me?all=true", 204)
	s.requireChatDenied(t, player, room.ID)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.visitorCaseJoin(t, player, room.ID, "", 403)).Code)
	s.patchParty(t, leader, room.ID, `{"password":"latest"}`, 200)
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.outbox_events
		WHERE type='subscription.revoked' AND data->>'room'=$1`, "party:"+room.ID.String()).Scan(&n))
	require.Zero(t, n, "離隊時已失去看房資格，再改密碼不能重複撤銷")
	s.visitorCaseJoin(t, player, room.ID, "latest", 204)
}

// 免審核的一般密碼房以申請自動入隊時，也要記下密碼已驗證：同帳號分身免重輸密碼，主動離隊後恢復看房。
func TestPartyVisitorPassword_AutoAcceptedApplicationKeepsVerification(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VAHEAD", 80)
	player := s.member(t, "VAMAIN", 60)
	alt := s.leaveAlt(t, player, "VAALT")
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"slots":[{},{},{}]`, `"requires_password":true`, `"password":"pass"`), http.StatusCreated)

	joined, _ := s.apply(t, player, room.ID, `,"password":"pass"`, http.StatusCreated)
	require.Equal(t, "ACCEPTED", joined.Status)
	s.enterQuick(t, alt, room.ID, "", http.StatusNoContent)
	other := s.member(t, "VAOTHER", 60)
	s.enterQuick(t, other, room.ID, "pass", http.StatusNoContent)
	second, _ := s.createParty(t, other, createBody(other.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	s.enterQuick(t, alt, second.ID, "", http.StatusNoContent)
	chat := "party:" + room.ID.String() + ":chat"
	host := dialTestWS(t, s.srv, leader.token)
	require.Equal(t, "ack", sendChat(t, host, chat, uuid.NewString(), "離隊前").Op)
	require.Equal(t, []string{"離隊前"}, chatBodies(s.partyMessages(t, player, room.ID)))

	s.removePartyMember(t, room.ID, player, "me?all=true", http.StatusNoContent)
	left := s.partyDetail(t, player, room.ID)
	require.True(t, left.Viewer.IsVisitor)
	require.False(t, left.Viewer.IsMember)
	require.Equal(t, "ack", sendChat(t, host, chat, uuid.NewString(), "離隊後").Op)
	require.Equal(t, []string{"離隊前", "離隊後"}, chatBodies(s.partyMessages(t, alt, room.ID)))
	s.leaveVisit(t, player, room.ID, http.StatusNoContent)
	s.requireChatDenied(t, player, room.ID)
	require.Empty(t, s.partyMessages(t, alt, second.ID))
	s.enterQuick(t, alt, room.ID, "pass", http.StatusNoContent)
	require.Empty(t, s.partyMessages(t, player, room.ID))
	require.Equal(t, "ack", sendChat(t, host, chat, uuid.NewString(), "重新進房").Op)
	require.Equal(t, []string{"重新進房"}, chatBodies(s.partyMessages(t, player, room.ID)))
	require.Equal(t, []string{"離隊前", "離隊後", "重新進房"}, chatBodies(s.partyMessages(t, other, room.ID)))
}

func TestPartyVisitorPassword_ChangeDuringAdmission(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VWAITL", 80)
	player := s.member(t, "VWAITP", 60)
	alt := s.leaveAlt(t, player, "VWAITA")
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"requires_password":true`, `"password":"one"`), 201)
	for _, tc := range []struct {
		method, suffix, oldPassword, newPassword string
	}{
		{http.MethodPut, "/visitors/me", "one", "two"},
		{http.MethodPost, "/members", "two", "three"},
	} {
		s.enterQuick(t, player, room.ID, tc.oldPassword, 204)
		r := s.raceOnAccountLock(t, alt, func() result {
			r, _ := s.send(t, tc.method, "/parties/"+room.ID.String()+tc.suffix, randomIP(), alt.token,
				fmt.Sprintf(`{"character_id":%q}`, alt.characterID))
			return r
		}, func() {
			s.patchParty(t, leader, room.ID, fmt.Sprintf(`{"password":%q}`, tc.newPassword), 200)
		})
		require.Equal(t, 403, r.status, string(r.body))
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, r).Code)
		require.Nil(t, s.partyDetail(t, leader, room.ID).Slots[1].Member)
	}
}

func TestPartyVisitorPassword_RollbackAndRemoval(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "VBHEAD", 80)
	player := s.member(t, "VBMAIN", 60)
	other := s.member(t, "VBOTHER", 70)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`, `"requires_password":true`, `"password":"abc"`), 201)
	occupied, _ := s.createParty(t, other, createBody(other.characterID, raid), 201)
	s.apply(t, player, occupied.ID, "", 201)
	s.enterQuick(t, player, room.ID, "abc", 204)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, s.visitorCaseJoin(t, player, room.ID, "", 409)).Code)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	s.patchParty(t, leader, room.ID, `{"requires_password":false}`, 200)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	var verified bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT password_verified FROM party.party_visitors WHERE party_id=$1 AND character_id=$2`, room.ID, player.characterID).Scan(&verified))
	require.False(t, verified)
	s.patchParty(t, leader, room.ID, `{"requires_password":true,"password":"abc"}`, 200)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, player, room.ID, "", 403)).Code)
}
