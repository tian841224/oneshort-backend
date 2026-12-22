//go:build integration

// 用途：看房者隊聊的端到端整合測試：起點、密碼與審核房、離房、設定變更撤銷，以及轉成正式隊員後的接手。

package app_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
)

func chatBodies(items []events.ChatMessageCreated) []string {
	out := make([]string, len(items))
	for i, m := range items {
		out[i] = m.Body
	}
	return out
}

func (s identityServer) leaveVisit(t *testing.T, a partyActor, id uuid.UUID, want int) result {
	t.Helper()
	r, _ := s.send(t, http.MethodDelete, "/parties/"+id.String()+"/visitors/me", randomIP(), a.token, "")
	require.Equal(t, want, r.status, string(r.body))
	return r
}

// 看房者在沒有資格時，歷史、訂閱與發言都被拒絕。
func (s identityServer) requireChatDenied(t *testing.T, a partyActor, id uuid.UUID) {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/parties/"+id.String()+"/messages", randomIP(), a.token, "")
	require.Equal(t, http.StatusNotFound, r.status, string(r.body))
	room := "party:" + id.String() + ":chat"
	ws := dialTestWS(t, s.srv, a.token)
	require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, ws, room).Code)
	require.Equal(t, "ACCESS_FORBIDDEN", sendChat(t, ws, room, uuid.NewString(), "不應寫入").Code)
}

func (s identityServer) chatRevocations(t *testing.T, a partyActor, partyID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.outbox_events AS e
		JOIN identity.character_profiles_v AS c ON e.room = 'account:' || c.account_id::text
		WHERE c.id = $1 AND e.type = 'subscription.revoked' AND e.data::text LIKE '%' || $2 || '%'`,
		a.characterID, "party:"+partyID.String()+":chat").Scan(&n))
	return n
}

func TestPartyVisitorChat_StartsAtEntryForOpenRooms(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"快速隊伍", []string{`"kind":"QUICK"`}},
		{"一般隊伍", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "VCLEAD", 80)
			player := s.member(t, "VCPLAY", 60)
			party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), tc.extra...), http.StatusCreated)
			room := "party:" + party.ID.String() + ":chat"
			host := dialTestWS(t, s.srv, leader.token)
			require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "進房前一").Op)
			require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "進房前二").Op)

			s.requireChatDenied(t, player, party.ID)
			s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
			require.Empty(t, s.partyMessages(t, player, party.ID), "進房前的訊息不顯示")

			require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "進房後一").Op)
			guest := dialTestWS(t, s.srv, player.token)
			require.Equal(t, "ack", subscribeRoom(t, guest, room).Op)
			require.Equal(t, "ack", sendChat(t, guest, room, uuid.NewString(), "看房者發言").Op)

			require.Equal(t, []string{"進房後一", "看房者發言"}, chatBodies(s.partyMessages(t, player, party.ID)))
			require.Equal(t, []string{"進房前一", "進房前二", "進房後一", "看房者發言"}, chatBodies(s.partyMessages(t, leader, party.ID)))
		})
	}
}

func TestPartyVisitorChat_PasswordRoomNeedsEntryNotJustVerification(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCPLDR", 80)
	player := s.member(t, "VCPPLY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"requires_password":true`, `"password":"abcd"`), http.StatusCreated)

	r, _ := s.send(t, http.MethodPost, "/parties/"+party.ID.String()+"/password-checks", randomIP(), player.token, `{"password":"abcd"}`)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	s.requireChatDenied(t, player, party.ID)

	s.enterQuick(t, player, party.ID, "wrong", http.StatusForbidden)
	s.requireChatDenied(t, player, party.ID)

	s.enterQuick(t, player, party.ID, "abcd", http.StatusNoContent)
	require.Empty(t, s.partyMessages(t, player, party.ID))
}

func TestPartyVisitorChat_ApprovalRoomsStayMemberOnly(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	for i, tc := range []struct {
		name  string
		extra []string
	}{
		{"快速審核房", []string{`"kind":"QUICK"`}},
		{"一般審核房", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leader := s.member(t, fmt.Sprintf("VCALDR%d", i), 80)
			player := s.member(t, fmt.Sprintf("VCAPLY%d", i), 60)
			party := s.approvalParty(t, leader, raid, tc.extra...)
			s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
			s.requireChatDenied(t, player, party.ID)
			s.apply(t, player, party.ID, "", http.StatusCreated)
			s.requireChatDenied(t, player, party.ID)
		})
	}
}

func TestPartyVisitorChat_LeavingRevokesAndReentryRestartsAfterLatest(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCLLDR", 80)
	player := s.member(t, "VCLPLY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), http.StatusCreated)
	room := "party:" + party.ID.String() + ":chat"
	host := dialTestWS(t, s.srv, leader.token)

	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "看房時").Op)
	require.Equal(t, []string{"看房時"}, chatBodies(s.partyMessages(t, player, party.ID)))

	s.leaveVisit(t, player, party.ID, http.StatusNoContent)
	require.Equal(t, 1, s.chatRevocations(t, player, party.ID))
	s.requireChatDenied(t, player, party.ID)
	s.leaveVisit(t, player, party.ID, http.StatusNoContent)

	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "離房期間").Op)
	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	require.Empty(t, s.partyMessages(t, player, party.ID), "重新進房從當下重算，不補發離房期間的訊息")
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "再次進房後").Op)
	require.Equal(t, []string{"再次進房後"}, chatBodies(s.partyMessages(t, player, party.ID)))
}

func TestPartyVisitorChat_RoomChangesRevokeUntilReentry(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCCLDR", 80)
	player := s.member(t, "VCCPLY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), http.StatusCreated)
	room := "party:" + party.ID.String() + ":chat"
	host := dialTestWS(t, s.srv, leader.token)

	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	s.patchParty(t, leader, party.ID, `{"requires_password":true,"password":"abcd"}`, http.StatusOK)
	require.Equal(t, 1, s.chatRevocations(t, player, party.ID))
	s.requireChatDenied(t, player, party.ID)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "換密碼期間").Op)

	s.enterQuick(t, player, party.ID, "abcd", http.StatusNoContent)
	require.Empty(t, s.partyMessages(t, player, party.ID), "換密碼後重新進房，不補發資格失效期間的訊息")
	s.patchParty(t, leader, party.ID, `{"requires_password":false,"requires_approval":true}`, http.StatusOK)
	require.Equal(t, 2, s.chatRevocations(t, player, party.ID))
	s.requireChatDenied(t, player, party.ID)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "審核房期間").Op)
	s.patchParty(t, leader, party.ID, `{"requires_approval":false}`, http.StatusOK)
	s.requireChatDenied(t, player, party.ID)

	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	require.Empty(t, s.partyMessages(t, player, party.ID), "改為審核房後重新進房，不補發資格失效期間的訊息")
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "再次進房後").Op)
	require.Equal(t, []string{"再次進房後"}, chatBodies(s.partyMessages(t, player, party.ID)))

	r, _ := s.send(t, http.MethodDelete, "/parties/"+party.ID.String(), randomIP(), leader.token, "")
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	s.requireChatDenied(t, player, party.ID)
}

func TestPartyVisitorChat_JoiningKeepsVisitorStart(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCJLDR", 80)
	player := s.member(t, "VCJPLY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	room := "party:" + party.ID.String() + ":chat"
	host := dialTestWS(t, s.srv, leader.token)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "進房前").Op)

	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "看房期間").Op)

	s.apply(t, player, party.ID, "", http.StatusCreated)
	require.True(t, s.partyDetail(t, player, party.ID).Viewer.IsMember)
	require.Equal(t, []string{"看房期間"}, chatBodies(s.partyMessages(t, player, party.ID)), "入隊後沿用看房起點，不補發更早的訊息")
	require.Equal(t, "ack", sendChat(t, dialTestWS(t, s.srv, player.token), room, uuid.NewString(), "正式隊員發言").Op)
	require.Len(t, s.partyMessages(t, leader, party.ID), 3)
}

func TestPartyVisitorChat_VoluntaryLeaveKeepsChatUntilLeavingRoom(t *testing.T) {
	for _, tc := range []struct {
		name string
		alt  bool
	}{
		{"離隊後獨自留在房內", false},
		{"分身已在房內", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "VCKLDR", 80)
			player := s.member(t, "VCKPLY", 60)
			party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
				`"requires_password":true`, `"password":"pass"`), http.StatusCreated)
			room := "party:" + party.ID.String() + ":chat"
			host := dialTestWS(t, s.srv, leader.token)
			require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "入隊前").Op)
			s.visitorCaseJoin(t, player, party.ID, "pass", http.StatusNoContent)
			require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "在隊時").Op)
			if tc.alt {
				alt := s.leaveAlt(t, player, "VCKALT")
				s.enterQuick(t, alt, party.ID, "", http.StatusNoContent)
			}
			s.removePartyMember(t, party.ID, player, "me?all=true", http.StatusNoContent)
			viewer := s.partyDetail(t, player, party.ID).Viewer
			require.True(t, viewer.IsVisitor)
			require.False(t, viewer.IsMember)
			require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "離隊後").Op)
			require.Equal(t, []string{"在隊時", "離隊後"}, chatBodies(s.partyMessages(t, player, party.ID)))
			require.Zero(t, s.chatRevocations(t, player, party.ID))
			ws := dialTestWS(t, s.srv, player.token)
			require.Equal(t, "ack", subscribeRoom(t, ws, room).Op)
			require.Equal(t, "ack", sendChat(t, ws, room, uuid.NewString(), "留在房內").Op)

			s.leaveVisit(t, player, party.ID, http.StatusNoContent)
			require.Equal(t, 1, s.chatRevocations(t, player, party.ID))
			s.requireChatDenied(t, player, party.ID)
		})
	}
}

func TestPartyVisitorChat_HidingClearsChatUntilReentry(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCHLDR", 80)
	player := s.member(t, "VCHPLY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), http.StatusCreated)
	room := "party:" + party.ID.String() + ":chat"
	host := dialTestWS(t, s.srv, leader.token)
	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	s.partyMessages(t, player, party.ID)

	s.patchParty(t, leader, party.ID, `{"hidden":true}`, http.StatusOK)
	require.Equal(t, 1, s.chatRevocations(t, player, party.ID))
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "隱藏期間").Op)
	s.patchParty(t, leader, party.ID, `{"hidden":false}`, http.StatusOK)
	require.True(t, s.partyDetail(t, player, party.ID).Viewer.IsVisitor, "看房狀態保留")
	s.requireChatDenied(t, player, party.ID)

	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	require.Empty(t, s.partyMessages(t, player, party.ID), "取消隱藏後重新進房，不補發資格失效期間的訊息")
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "再次進房後").Op)
	require.Equal(t, []string{"再次進房後"}, chatBodies(s.partyMessages(t, player, party.ID)))
}

func TestPartyVisitorChat_ResendKeepsStartAndAccountUsesEarliest(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCELDR", 80)
	player := s.member(t, "VCEPLY", 60)
	alt := s.leaveAlt(t, player, "VCEALT")
	outsider := s.leaveAlt(t, player, "VCEOUT")
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), http.StatusCreated)
	room := "party:" + party.ID.String() + ":chat"
	host := dialTestWS(t, s.srv, leader.token)

	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "第一則").Op)
	s.enterQuick(t, alt, party.ID, "", http.StatusNoContent)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "第二則").Op)
	s.enterQuick(t, player, party.ID, "", http.StatusNoContent)
	require.Equal(t, []string{"第一則", "第二則"}, chatBodies(s.partyMessages(t, player, party.ID)), "重送不重算，同帳號以最早起點讀取")

	switchTo := func(a partyActor) {
		t.Helper()
		r, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), player.token, fmt.Sprintf(`{"current_character_id":%q}`, a.characterID))
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}
	ws := dialTestWS(t, s.srv, player.token)
	require.Equal(t, "ack", subscribeRoom(t, ws, room).Op)
	switchTo(alt)
	require.Equal(t, "ack", sendChat(t, ws, room, uuid.NewString(), "有看房紀錄的角色").Op)
	switchTo(outsider)
	require.Equal(t, "ACCESS_FORBIDDEN", sendChat(t, ws, room, uuid.NewString(), "沒進房的角色").Code)
}

func TestPartyVisitorChat_GuestLogoutRevokesChat(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCGLDR", 80)
	guest := s.guestActor(t)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), http.StatusCreated)
	s.enterQuick(t, guest, party.ID, "", http.StatusNoContent)
	s.partyMessages(t, guest, party.ID)

	s.logoutBeforeGuest(t, guest)
	require.Equal(t, 1, s.chatRevocations(t, guest, party.ID))
}
