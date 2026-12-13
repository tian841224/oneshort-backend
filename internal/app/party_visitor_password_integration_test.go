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

func TestPartyVisitorPassword_SharedWithinAccountAndRoom(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VPHEAD", 80)
	player := s.member(t, "VPMAIN", 60)
	alt := s.leaveAlt(t, player, "VPALT")
	other := s.member(t, "VPOTHER", 65)
	raid := s.firstRaidTargetID(t)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"kind":"QUICK"`, `"slots":[{},{},{}]`, `"requires_password":true`, `"password":"pass"`, `"channel":"11"`), 201)

	// 限時檢視授權只開放詳情。另一個帳號驗證進房後也不會替這個帳號解鎖。
	r, _ := s.send(t, http.MethodPost, "/parties/"+room.ID.String()+"/password-checks", randomIP(), other.token, `{"password":"pass"}`)
	require.Equal(t, 204, r.status, string(r.body))
	require.False(t, s.partyDetail(t, other, room.ID).Viewer.IsVisitor)
	s.enterQuick(t, player, room.ID, "pass", 204)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, other, room.ID, "", 403)).Code)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.visitorCaseJoin(t, other, room.ID, "", 403)).Code)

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
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.visitorCaseJoin(t, player, room.ID, "", 403)).Code)
	s.patchParty(t, leader, room.ID, `{"password":"latest"}`, 200)
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.outbox_events
		WHERE type='subscription.revoked' AND data->>'room'=$1`, "party:"+room.ID.String()).Scan(&n))
	require.Zero(t, n, "離隊時已失去看房資格，再改密碼不能重複撤銷")
	s.visitorCaseJoin(t, player, room.ID, "latest", 204)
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
