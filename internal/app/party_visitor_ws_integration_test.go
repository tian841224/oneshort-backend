//go:build integration

// 用途：以 WebSocket 驗證看房者的隊伍狀態訂閱與資格變更後的撤銷。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func TestPartyVisitor_StatusSubscription(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VWSLDR", 80)
	player := s.member(t, "VWSPLY", 60)
	party := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"kind":"QUICK"`)
	room := "party:" + party.ID.String()
	ws := dialTestWS(t, s.srv, player.token)
	subscribe := func(target string, want bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		r := lobbyWSCall(t, ctx, ws, map[string]string{"op": "subscribe", "ref": "subscribe", "room": target})
		if want {
			require.Equal(t, "ack", r.Op)
			return
		}
		require.Equal(t, "ACCESS_FORBIDDEN", r.Code)
	}
	subscribe(realtime.RoomPartiesPublic, true)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	revoked := func(withChat bool) {
		t.Helper()
		event := readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
		var data realtime.SubscriptionRevoked
		require.NoError(t, json.Unmarshal(event.Data, &data))
		require.True(t, data.Matches(room))
		require.Equal(t, withChat, data.Matches(room+":chat"))
		var id string
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id::text FROM platform.outbox_events AS e
			WHERE room=$1 AND type='subscription.revoked' AND (data->>'room'=$2 OR data->'rooms' @> to_jsonb($2::text))
			ORDER BY e.id DESC LIMIT 1`, event.Room, room).Scan(&id))
		require.Equal(t, id, event.ID)
	}
	subscribe(room, false)
	s.enterQuick(t, player, party.ID, "", 204)
	subscribe(room, true)
	subscribe(room+":chat", false)
	subscribe(room+":other", false)
	app, _ := s.apply(t, player, party.ID, "", 201)
	revoked(false)
	subscribe(room, false)
	r, _ := s.send(t, http.MethodDelete, fmt.Sprintf("/parties/%s/applications/%s", party.ID, app.ID), randomIP(), player.token, "")
	require.Equal(t, 204, r.status, string(r.body))
	subscribe(room, true)
	s.patchParty(t, leader, party.ID, `{"requires_approval":false,"requires_password":true,"password":"first"}`, 200)
	revoked(false)
	subscribe(room, false)
	s.enterQuick(t, player, party.ID, "first", 204)
	subscribe(room, true)
	s.patchParty(t, leader, party.ID, `{"password":"second"}`, 200)
	revoked(true)
	subscribe(room, false)
	s.visitorCaseJoin(t, player, party.ID, "second", 204)
	subscribe(room, true)
	s.removePartyMember(t, party.ID, player, "me?all=true", 204)
	subscribe(room+":chat", true)
	s.leaveVisit(t, player, party.ID, http.StatusNoContent)
	revoked(true)
	subscribe(room, false)
	subscribe(room+":chat", false)
	s.enterQuick(t, player, party.ID, "second", 204)
	subscribe(room, true)
	subscribe(room+":chat", true)

	// 讓同一筆撤銷的 outbox 副本在重新訂閱後才送達。必須仍能收到最新狀態。
	updated := s.patchParty(t, leader, party.ID, `{"title":"重新集合"}`, 200)
	var detail partyBody
	updated.decode(t, &detail)
	_, more, err := s.container.OutboxDispatcher.DispatchOnce(t.Context())
	require.NoError(t, err)
	require.False(t, more)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool {
		require.NotEqual(t, realtime.EventSubscriptionRevoked, e.Type, "同一筆撤銷不能使新訂閱失效")
		if e.Room != room || e.Type != "party.updated" {
			return false
		}
		var data struct {
			Revision int64 `json:"revision"`
		}
		require.NoError(t, json.Unmarshal(e.Data, &data))
		return data.Revision == detail.Revision
	})
}

func TestPartyVisitor_KickLimitWithOtherCharacters(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending bool
	}{
		{"另一角色還在隊，第三個角色正在看房", false},
		{"另一角色還在隊，第三個角色仍待審", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "VKLDR", 80)
			player := s.member(t, "VKPLY", 60)
			staying := s.leaveAlt(t, player, "VKSTAY")
			waiting := s.leaveAlt(t, player, "VKWAIT")
			party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{},{},{}]`), 201)
			s.visitorCaseJoin(t, staying, party.ID, "", 204)
			var application applicationBody
			visits := func() int {
				t.Helper()
				var count int
				require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_visitors WHERE party_id=$1`, party.ID).Scan(&count))
				return count
			}
			for i := range 3 {
				s.visitorCaseJoin(t, player, party.ID, "", 204)
				if i == 2 {
					if tc.pending {
						s.patchParty(t, leader, party.ID, `{"requires_approval":true}`, 200)
						application, _ = s.apply(t, waiting, party.ID, "", 201)
					} else {
						s.enterQuick(t, waiting, party.ID, "", 204)
						require.Equal(t, 1, visits())
					}
				}
				slot := s.partyDetail(t, leader, party.ID).Slots[2]
				require.Equal(t, player.characterID, slot.Member.Character.ID)
				s.removePartyMember(t, party.ID, leader, slot.Member.MemberID.String(), 204)
			}
			require.Zero(t, visits())
			require.True(t, s.partyDetail(t, staying, party.ID).Viewer.IsMember)
			require.Equal(t, "PARTY_KICK_LIMIT_REACHED", problem(t, s.enterQuick(t, waiting, party.ID, "", 403)).Code)
			s.removePartyMember(t, party.ID, staying, "me?all=true", 204)
			if tc.pending {
				r, _ := s.send(t, http.MethodDelete, fmt.Sprintf("/parties/%s/applications/%s", party.ID, application.ID), randomIP(), player.token, "")
				require.Equal(t, 204, r.status, string(r.body))
			}
			require.Zero(t, visits())
			viewer := s.partyDetail(t, player, party.ID).Viewer
			require.False(t, viewer.IsVisitor)
			require.False(t, viewer.IsMember)
			require.False(t, viewer.HasPendingApplication)
			s.requireChatDenied(t, player, party.ID)
			ws := dialTestWS(t, s.srv, player.token)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reply := lobbyWSCall(t, ctx, ws, map[string]string{"op": "subscribe", "room": "party:" + party.ID.String(), "ref": "status"})
			require.Equal(t, "ACCESS_FORBIDDEN", reply.Code)
		})
	}
}
