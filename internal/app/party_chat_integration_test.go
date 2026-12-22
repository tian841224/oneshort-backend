//go:build integration

// 用途：從 HTTP 與 WebSocket 驗證隊伍聊天的資格、歷史範圍、發言與訂閱撤銷。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func sendChat(t *testing.T, ws *websocket.Conn, room, key, body string) lobbyWSReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return lobbyWSCall(t, ctx, ws, map[string]string{
		"op": "chat.send", "ref": "send", "room": room, "client_msg_id": key, "body": body,
	})
}

func subscribeRoom(t *testing.T, ws *websocket.Conn, room string) lobbyWSReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return lobbyWSCall(t, ctx, ws, map[string]string{"op": "subscribe", "ref": "sub", "room": room})
}

func (s identityServer) partyMessages(t *testing.T, actor partyActor, id uuid.UUID) []events.ChatMessageCreated {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/parties/"+id.String()+"/messages", randomIP(), actor.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Contains(t, r.header.Get("Content-Type"), "application/json")
	var page struct {
		Items      []events.ChatMessageCreated `json:"items"`
		NextCursor json.RawMessage             `json:"next_cursor"`
	}
	r.decode(t, &page)
	require.NotNil(t, page.Items)
	require.Equal(t, "null", string(page.NextCursor))
	return page.Items
}

func TestPartyChat_Access(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CALDR", 80)
	player := s.member(t, "CAPLY", 60)
	party := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"kind":"QUICK"`)
	room := "party:" + party.ID.String() + ":chat"
	denied := func(actor partyActor, status int, httpCode, wsCode string) {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, "/parties/"+party.ID.String()+"/messages", randomIP(), actor.token, "")
		require.Equal(t, status, r.status, string(r.body))
		require.Equal(t, httpCode, problem(t, r).Code)
		ws := dialTestWS(t, s.srv, actor.token)
		require.Equal(t, wsCode, subscribeRoom(t, ws, room).Code)
		require.Equal(t, wsCode, sendChat(t, ws, room, uuid.NewString(), "不應寫入").Code)
	}
	denied(partyActor{}, 401, "ACCESS_SESSION_REQUIRED", "ACCESS_SESSION_REQUIRED")
	denied(player, 404, "PARTY_NOT_FOUND", "ACCESS_FORBIDDEN")
	s.enterQuick(t, player, party.ID, "", 204)
	denied(player, 404, "PARTY_NOT_FOUND", "ACCESS_FORBIDDEN")
	app, _ := s.apply(t, player, party.ID, "", 201)
	require.Equal(t, "PENDING", app.Status)
	denied(player, 404, "PARTY_NOT_FOUND", "ACCESS_FORBIDDEN")
	require.Empty(t, s.partyMessages(t, leader, party.ID))
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='CLOSED', close_reason='LEADER_CLOSED', closed_at=$2 WHERE id=$1`, party.ID, s.clk.Now())
	require.NoError(t, err)
	denied(leader, 404, "PARTY_NOT_FOUND", "ACCESS_FORBIDDEN")
}

func TestPartyChat_SeparatesLobbyRateLimit(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CRLDR", 80)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	room := "party:" + party.ID.String() + ":chat"
	ws := dialTestWS(t, s.srv, leader.token)

	require.Equal(t, "REQUEST_VALIDATION_FAILED", sendChat(t, ws, room, "abc", "識別碼錯誤").Code)
	lobby := sendChat(t, ws, "lobby", uuid.NewString(), "大廳")
	require.Equal(t, "ack", lobby.Op, lobby.Code)
	require.NotEmpty(t, lobby.Data)
	for range 4 {
		reply := sendChat(t, ws, room, uuid.NewString(), "隊聊")
		require.Equal(t, "ack", reply.Op, reply.Code)
		require.NotEmpty(t, reply.Data)
	}
	for target, seconds := range map[string]int{room: 1, "lobby": 5} {
		limited := sendChat(t, ws, target, uuid.NewString(), "超過額度")
		require.Equal(t, "REQUEST_RATE_LIMITED", limited.Code)
		require.Equal(t, seconds, limited.RetryAfter)
		blank := sendChat(t, ws, target, uuid.NewString(), " \t ")
		require.Equal(t, "ack", blank.Op)
		require.Empty(t, blank.Data)
	}
	require.Len(t, s.partyMessages(t, leader, party.ID), 4)
}

func TestPartyChat_HistoryWindow(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CHLDR", 80)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	s.clk.Advance(24 * time.Hour)
	insert := func(first, last int) {
		t.Helper()
		_, err := s.pool.Exec(t.Context(), `
			INSERT INTO messaging.chat_messages (channel_type, channel_id, sender_character_id, client_msg_id, body, created_at)
			SELECT 'PARTY', $1, $2, gen_random_uuid(), num::text, $3::timestamptz + num * interval '1 second'
			FROM generate_series($4::int, $5::int) AS num`, party.ID, leader.characterID, s.clk.Now().Add(-24*time.Hour), first, last)
		require.NoError(t, err)
	}
	insert(0, 1)
	items := s.partyMessages(t, leader, party.ID)
	require.Len(t, items, 1)
	require.Equal(t, "1", items[0].Body)
	insert(2, 101)
	items = s.partyMessages(t, leader, party.ID)
	require.Len(t, items, 100)
	for i, item := range items {
		require.Equal(t, fmt.Sprint(i+2), item.Body)
	}
}

func TestPartyChat_AutoAcceptedRejoinKeepsSubscriptions(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CJRHOST", 80)
	player := s.member(t, "CJRPLY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	state := realtime.PartyRoom(party.ID)
	chat := realtime.PartyChatRoom(party.ID)
	ws := dialTestWS(t, s.srv, player.token)
	require.Equal(t, "ack", subscribeRoom(t, ws, realtime.RoomPartiesPublic).Op)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	host := dialTestWS(t, s.srv, leader.token)
	require.Equal(t, "ack", sendChat(t, host, chat, uuid.NewString(), "首次入隊前").Op)
	s.visitorCaseJoin(t, player, party.ID, "", http.StatusNoContent)
	require.Equal(t, "ack", sendChat(t, host, chat, uuid.NewString(), "首次在隊時").Op)

	require.Equal(t, "ack", subscribeRoom(t, ws, state).Op)
	require.Equal(t, "ack", subscribeRoom(t, ws, chat).Op)

	s.removePartyMember(t, party.ID, player, "me?all=true", http.StatusNoContent)
	require.True(t, s.partyDetail(t, player, party.ID).Viewer.IsVisitor)
	joined, _ := s.apply(t, player, party.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", joined.Status)
	after := s.partyDetail(t, player, party.ID)
	require.True(t, after.Viewer.IsMember)
	require.Equal(t, "ack", sendChat(t, host, chat, uuid.NewString(), "重新入隊後").Op)
	require.Equal(t, []string{"首次在隊時", "重新入隊後"}, chatBodies(s.partyMessages(t, player, party.ID)))
	delivered := readWSUntil(t, ws, func(e realtime.WireEvent) bool {
		require.NotEqual(t, realtime.EventSubscriptionRevoked, e.Type)
		return e.Room == chat && e.Type == events.TypeChatMessageCreated
	})
	require.Contains(t, string(delivered.Data), "重新入隊後")
	require.Zero(t, s.chatRevocations(t, player, party.ID))
	_, more, err := s.container.OutboxDispatcher.DispatchOnce(t.Context())
	require.NoError(t, err)
	require.False(t, more)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool {
		require.NotEqual(t, realtime.EventSubscriptionRevoked, e.Type)
		if e.Room != state || e.Type != events.TypePartyMemberJoined {
			return false
		}
		var data events.PartyMemberJoined
		require.NoError(t, json.Unmarshal(e.Data, &data))
		return data.Revision == after.Revision
	})
}

func TestPartyChat_ContinuousMembershipAndCurrentCharacter(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CMLDR", 80)
	player := s.member(t, "CMMAIN", 60)
	alt := s.leaveAlt(t, player)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"slots":[{},{},{}]`), 201)
	room := "party:" + party.ID.String() + ":chat"
	host := dialTestWS(t, s.srv, leader.token)
	ws := dialTestWS(t, s.srv, player.token)
	switchTo := func(actor partyActor) {
		t.Helper()
		r, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), player.token,
			fmt.Sprintf(`{"current_character_id":%q}`, actor.characterID))
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}

	// 整段對話與進出隊伍共用同一個時間戳，歷史仍須區分每次入隊的起點。
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "入隊前").Op)
	s.visitorCaseJoin(t, player, party.ID, "", 204)
	require.Empty(t, s.partyMessages(t, player, party.ID))
	key := uuid.NewString()
	switchTo(alt)
	require.Equal(t, "ACCESS_FORBIDDEN", sendChat(t, ws, room, key, "報到").Code)
	require.Equal(t, "ack", subscribeRoom(t, dialTestWS(t, s.srv, alt.token), room).Op)
	require.Empty(t, s.partyMessages(t, alt, party.ID))
	switchTo(player)
	require.Equal(t, "ack", sendChat(t, ws, room, key, "報到").Op)
	s.visitorCaseJoin(t, alt, party.ID, "", 204)
	switchTo(alt)
	conflict := sendChat(t, ws, room, key, "報到")
	require.Equal(t, "MESSAGING_CHAT_CLIENT_ID_CONFLICT", conflict.Code)
	require.Empty(t, conflict.Data)
	require.Equal(t, "ack", sendChat(t, ws, room, uuid.NewString(), "換角了").Op)
	s.removePartyMember(t, party.ID, player, "me?character_id="+player.characterID.String(), 204)
	items := s.partyMessages(t, alt, party.ID)
	require.Len(t, items, 2)
	require.Equal(t, "報到", items[0].Body)
	require.Equal(t, player.characterID, items[0].Sender.ID)
	require.Equal(t, "玩家CMMAIN", items[0].Sender.Name)
	require.Equal(t, "換角了", items[1].Body)
	require.Equal(t, alt.characterID, items[1].Sender.ID)
	require.Equal(t, "分身", items[1].Sender.Name)

	s.removePartyMember(t, party.ID, alt, "me?all=true", 204)
	require.Equal(t, []string{"報到", "換角了"}, chatBodies(s.partyMessages(t, alt, party.ID)))
	s.leaveVisit(t, alt, party.ID, http.StatusNoContent)
	r, _ := s.send(t, http.MethodGet, "/parties/"+party.ID.String()+"/messages", randomIP(), alt.token, "")
	require.Equal(t, 404, r.status)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "離房期間").Op)
	s.visitorCaseJoin(t, alt, party.ID, "", 204)
	require.Empty(t, s.partyMessages(t, alt, party.ID))
	require.Equal(t, "ack", sendChat(t, host, room, uuid.NewString(), "歡迎回來").Op)
	items = s.partyMessages(t, alt, party.ID)
	require.Len(t, items, 1)
	require.Equal(t, "歡迎回來", items[0].Body)
	require.Len(t, s.partyMessages(t, leader, party.ID), 5)
}

func TestPartyChat_DeliveryRetryAndRevocation(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CDLDR", 80)
	member := s.guestActor(t)
	visitor := s.member(t, "CDVIEW", 60)
	raid := s.firstRaidTargetID(t)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`, `"slots":[{},{},{}]`), 201)
	s.visitorCaseJoin(t, member, party.ID, "", 204)
	s.enterQuick(t, visitor, party.ID, "", 204)
	state := "party:" + party.ID.String()
	room := state + ":chat"
	reader := dialTestWS(t, s.srv, member.token)
	subscribe := func(ws *websocket.Conn, target string) {
		t.Helper()
		reply := subscribeRoom(t, ws, target)
		require.Equal(t, "ack", reply.Op, reply.Code)
	}
	subscribe(reader, realtime.RoomPartiesPublic)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, reader, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	subscribe(reader, room)
	viewer := dialTestWS(t, s.srv, visitor.token)
	subscribe(viewer, realtime.RoomPartiesPublic)
	subscribe(viewer, state)
	sender := dialTestWS(t, s.srv, leader.token)

	key := uuid.NewString()
	const body = "  <一起出發>  "
	ack := sendChat(t, sender, room, key, body)
	require.Equal(t, "ack", ack.Op, ack.Code)
	ev := readWSUntil(t, reader, func(ev realtime.WireEvent) bool { return ev.Type == "chat.message_created" })
	require.Equal(t, room, ev.Room)
	require.Regexp(t, "^[1-9][0-9]*$", ev.ID)
	require.JSONEq(t, fmt.Sprintf(`{"message_id":%q,"created_at":%q}`, ev.ID, s.clk.Now().Format(time.RFC3339)), string(ack.Data))
	leaderCode := s.playerCode(t, leader.characterID)
	want := events.ChatMessageCreated{
		MessageID: ev.ID, CreatedAt: s.clk.Now(), Body: body,
		Sender: events.ChatSender{ID: leader.characterID, PlayerCode: &leaderCode, Name: "玩家CDLDR", JobClassID: 100, Level: 80},
	}
	data, err := json.Marshal(want)
	require.NoError(t, err)
	require.JSONEq(t, string(data), string(ev.Data))
	retry := sendChat(t, sender, room, key, body)
	require.Equal(t, "ack", retry.Op)
	require.JSONEq(t, string(ack.Data), string(retry.Data))
	blank := sendChat(t, sender, room, uuid.NewString(), " \t\n ")
	require.Equal(t, "ack", blank.Op)
	require.Empty(t, blank.Data)
	other, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`), 201)
	for _, conflict := range []lobbyWSReply{
		sendChat(t, sender, room, key, "<一起出發>"),
		sendChat(t, sender, "lobby", key, body),
		sendChat(t, sender, "party:"+other.ID.String()+":chat", key, body),
	} {
		require.Equal(t, "MESSAGING_CHAT_CLIENT_ID_CONFLICT", conflict.Code)
		require.Empty(t, conflict.Data)
	}
	require.Equal(t, []events.ChatMessageCreated{want}, s.partyMessages(t, member, party.ID))
	require.Empty(t, s.partyMessages(t, leader, other.ID))

	// 兩條連線都收到後送的公開事件，才能判斷是否有重複發布或把聊天送進狀態房。
	checkNoChat := func() {
		t.Helper()
		marker := uuid.NewString()
		s.container.Publisher.PublishDirect(t.Context(), realtime.DirectEvent{ID: marker, Room: realtime.RoomPartiesPublic, Type: "test.marker"})
		for _, conn := range []*websocket.Conn{reader, viewer} {
			readWSUntil(t, conn, func(e realtime.WireEvent) bool {
				require.NotEqual(t, "chat.message_created", e.Type)
				return e.ID == marker
			})
		}
	}
	checkNoChat()
	s.removePartyMember(t, party.ID, member, "me?all=true", 204)
	s.clk.Advance(time.Second)
	require.Equal(t, "ack", sendChat(t, sender, room, uuid.NewString(), "仍在房內").Op)
	delivered := readWSUntil(t, reader, func(e realtime.WireEvent) bool {
		require.NotEqual(t, realtime.EventSubscriptionRevoked, e.Type)
		return e.Type == "chat.message_created"
	})
	require.Equal(t, room, delivered.Room)
	require.Contains(t, string(delivered.Data), "仍在房內")
	s.leaveVisit(t, member, party.ID, http.StatusNoContent)
	revoked := readWSUntil(t, reader, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
	var revocation realtime.SubscriptionRevoked
	require.NoError(t, json.Unmarshal(revoked.Data, &revocation))
	require.True(t, revocation.Matches(room))
	require.Equal(t, "ACCESS_FORBIDDEN", sendChat(t, reader, room, uuid.NewString(), "已離房").Code)
	require.Equal(t, "ack", sendChat(t, sender, room, uuid.NewString(), "下一場").Op)
	checkNoChat()
}
