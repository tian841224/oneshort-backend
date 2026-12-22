//go:build integration

// 用途：從 HTTP 驗證多角色離隊、踢人、通知與訂閱撤銷。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func (s identityServer) leaveAlt(t *testing.T, owner partyActor, code string) partyActor {
	t.Helper()
	res, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), owner.token, fmt.Sprintf(`{"code":%q,"player_code":%q,"name":"分身","job_class_id":100,"level":60}`, code, uuid.NewString()[:8]))
	require.Equal(t, http.StatusCreated, res.status, string(res.body))
	var ch struct {
		ID uuid.UUID `json:"id"`
	}
	res.decode(t, &ch)
	return partyActor{token: owner.token, characterID: ch.ID}
}

func (s identityServer) removePartyMember(t *testing.T, partyID uuid.UUID, actor partyActor, target string, want int) result {
	t.Helper()
	res, _ := s.send(t, http.MethodDelete, "/parties/"+partyID.String()+"/members/"+target, randomIP(), actor.token, "")
	require.Equal(t, want, res.status, string(res.body))
	if want == http.StatusNoContent {
		require.Empty(t, res.body)
	}
	return res
}

func (s identityServer) partyRevocations(t *testing.T, partyID uuid.UUID, actor partyActor) int {
	t.Helper()
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `
    SELECT count(*) FROM platform.outbox_events e JOIN identity.characters c ON e.room = 'account:' || c.account_id::text
    WHERE e.type='subscription.revoked' AND c.id=$1 AND e.data->'rooms' @> jsonb_build_array($2::text,$3::text)`,
		actor.characterID, "party:"+partyID.String(), "party:"+partyID.String()+":chat").Scan(&n))
	return n
}

// 不啟動 outbox 派送器，讓 WebSocket 只收到交易提交後快速通道送出的撤銷事件。
func (s identityServer) watchPartyRevocations(t *testing.T, partyID uuid.UUID, player partyActor) func(want int) {
	t.Helper()
	var accountID uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT account_id FROM identity.characters WHERE id=$1`, player.characterID).Scan(&accountID))
	room := realtime.AccountRoom(accountID)
	ws := dialTestWS(t, s.srv, player.token)
	// 等伺服器登記完連線才啟動首次同步，避免在握手期間收到重新連線要求。
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.Equal(t, "ack", lobbyWSCall(t, ctx, ws, map[string]string{
		"op": "subscribe", "room": realtime.RoomPartiesPublic, "ref": "ready",
	}).Op)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })

	return func(want int) {
		t.Helper()
		// 用同一個帳號房間的標記事件劃分每次操作，零筆與重複發布都不靠等待時間判斷。
		s.container.Publisher.PublishDirect(t.Context(), realtime.DirectEvent{Room: room, Type: "test.marker"})
		got := 0
		readWSUntil(t, ws, func(ev realtime.WireEvent) bool {
			if ev.Type == realtime.EventSubscriptionRevoked {
				var eventID string
				require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id::text FROM platform.outbox_events
					WHERE room=$1 AND type='subscription.revoked' AND data->'rooms' @> jsonb_build_array($2::text)
					ORDER BY id DESC LIMIT 1`, room, realtime.PartyRoom(partyID)).Scan(&eventID))
				require.Equal(t, eventID, ev.ID)
				require.Equal(t, room, ev.Room)
				var revoked realtime.SubscriptionRevoked
				require.NoError(t, json.Unmarshal(ev.Data, &revoked))
				require.Empty(t, revoked.Room)
				require.Empty(t, revoked.RoomPrefixes)
				require.ElementsMatch(t, []string{"party:" + partyID.String(), "party:" + partyID.String() + ":chat"}, revoked.Rooms)
				got++
			}
			return ev.Type == "test.marker" && ev.Room == room
		})
		require.Equal(t, want, got, "交易提交後直接送達的訂閱撤銷次數")
	}
}

func TestPartyLeave_MultipleCharacters(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "LVLEAD", 80)
	player := s.member(t, "LVMAIN", 60)
	alt := s.leaveAlt(t, player, "LVALT")
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"slots":[{},{},{}]`), http.StatusCreated)
	s.apply(t, player, pb.ID, "", http.StatusCreated)
	s.apply(t, alt, pb.ID, "", http.StatusCreated)
	checkDirect := s.watchPartyRevocations(t, pb.ID, player)
	s.removePartyMember(t, pb.ID, player, "me?character_id="+alt.characterID.String(), http.StatusNoContent)
	checkDirect(0)
	detail := s.partyDetail(t, player, pb.ID)
	require.True(t, detail.Viewer.IsMember)
	require.Equal(t, player.characterID, detail.Slots[1].Member.Character.ID)
	require.Nil(t, detail.Slots[2].Member)
	require.Empty(t, s.partyMessages(t, player, pb.ID))
	require.Equal(t, "RECRUITING", detail.Status)
	require.EqualValues(t, 4, detail.Revision)
	require.Equal(t, 0, s.partyRevocations(t, pb.ID, player))
	require.NotContains(t, s.notificationTypes(t, leader), "party.status_changed")
	require.Contains(t, s.notificationTypes(t, leader), "party.member_left")
	s.apply(t, alt, pb.ID, "", http.StatusCreated)
	before := len(s.notificationTypes(t, leader))
	s.removePartyMember(t, pb.ID, player, "me?all=true", http.StatusNoContent)
	checkDirect(0)
	detail = s.partyDetail(t, player, pb.ID)
	require.False(t, detail.Viewer.IsMember)
	require.True(t, detail.Viewer.IsVisitor)
	require.EqualValues(t, 6, detail.Revision)
	require.Zero(t, s.partyRevocations(t, pb.ID, player))
	s.leaveVisit(t, player, pb.ID, http.StatusNoContent)
	checkDirect(1)
	require.Equal(t, 1, s.partyRevocations(t, pb.ID, player))
	require.Equal(t, 2, s.outboxCount(t, "party.member_left", pb.ID))
	require.Len(t, s.notificationTypes(t, leader), before+1)
	s.createParty(t, alt, createBody(alt.characterID, raid), http.StatusCreated)
	_, r := s.createParty(t, player, createBody(player.characterID, raid), http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, r).Code)
}

func TestPartyLeave_ProtectLeaderAndOtherAccounts(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "LVLDR", 80)
	other := s.member(t, "LVOTHER", 60)
	alt := s.leaveAlt(t, leader, "LVLALT")
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), http.StatusCreated)
	s.apply(t, alt, pb.ID, "", http.StatusCreated)
	s.apply(t, other, pb.ID, "", http.StatusCreated)
	s.removePartyMember(t, pb.ID, leader, "me", http.StatusBadRequest)
	s.removePartyMember(t, pb.ID, leader, "me?all=true&character_id="+alt.characterID.String(), http.StatusBadRequest)
	s.removePartyMember(t, pb.ID, other, "me?character_id="+alt.characterID.String(), http.StatusNotFound)
	r := s.removePartyMember(t, pb.ID, leader, "me?character_id="+leader.characterID.String(), http.StatusConflict)
	require.Equal(t, "PARTY_LEADER_CANNOT_LEAVE", problem(t, r).Code)
	s.removePartyMember(t, pb.ID, leader, "me?all=true", http.StatusNoContent)
	detail := s.partyDetail(t, leader, pb.ID)
	require.True(t, detail.Viewer.IsManager)
	require.Nil(t, detail.Slots[1].Member)
	require.Equal(t, other.characterID, detail.Slots[2].Member.Character.ID)
	require.Equal(t, 0, s.partyRevocations(t, pb.ID, leader))
}

func TestPartyKick_AuthorizationAndNotifications(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "KICKLDR", 80)
	player := s.member(t, "KICKPLY", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	s.apply(t, player, pb.ID, "", http.StatusCreated)
	checkDirect := s.watchPartyRevocations(t, pb.ID, player)
	var memberID, leaderID uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id FROM party.party_members WHERE party_id=$1 AND role='MEMBER'`, pb.ID).Scan(&memberID))
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id FROM party.party_members WHERE party_id=$1 AND role='LEADER'`, pb.ID).Scan(&leaderID))
	s.removePartyMember(t, pb.ID, partyActor{}, memberID.String(), http.StatusUnauthorized)
	s.removePartyMember(t, pb.ID, player, memberID.String(), http.StatusForbidden)
	s.removePartyMember(t, pb.ID, leader, leaderID.String(), http.StatusConflict)
	checkDirect(0)
	s.removePartyMember(t, pb.ID, leader, memberID.String(), http.StatusNoContent)
	checkDirect(1)
	r := s.removePartyMember(t, pb.ID, leader, memberID.String(), http.StatusNotFound)
	checkDirect(0)
	require.Equal(t, "PARTY_MEMBER_NOT_FOUND", problem(t, r).Code)
	require.Equal(t, 1, s.partyRevocations(t, pb.ID, player))
	require.Contains(t, s.notificationTypes(t, player), "party.member_kicked")
	require.Contains(t, s.notificationTypes(t, leader), "party.member_left")
	require.Equal(t, 1, s.outboxCount(t, "party.member_left", pb.ID))
	var reason string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT leave_reason FROM party.party_members WHERE id=$1 AND left_at IS NOT NULL`, memberID).Scan(&reason))
	require.Equal(t, "KICKED", reason)
}
