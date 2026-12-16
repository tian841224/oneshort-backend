//go:build integration

// 用途：從公開入口驗證一對一私訊的歷史、同步與退出資格。
package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

const dmRooms = "/me/direct-rooms"

func newDMServer(t *testing.T) identityServer {
	t.Helper()
	s, _ := newDMServerWithDiscord(t)
	return s
}

func newDMServerWithDiscord(t *testing.T) (identityServer, *discord.Fake) {
	t.Helper()
	dc := discord.NewFake(frontend + "/auth/discord/callback")
	c := newContainerWithDiscord(t, dc)
	h, err := c.HTTPHandlerWithTestRoutes(c.Messaging.DirectRoutes())
	require.NoError(t, err)
	return startIdentityServer(t, c, h), dc
}

func TestDirectRoutesNotMounted(t *testing.T) {
	c := newContainer(t)
	for _, env := range []config.Env{config.EnvLocal, config.EnvDemo, config.EnvProduction} {
		t.Run(string(env), func(t *testing.T) {
			c.Config.AppEnv = env
			h, _, err := c.HTTPHandler()
			require.NoError(t, err)
			s := identityServer{srv: httptest.NewServer(h)}
			t.Cleanup(s.srv.Close)
			id := "/" + uuid.NewString()
			for _, tc := range []struct{ method, suffix string }{
				{http.MethodPost, ""},
				{http.MethodGet, ""},
				{http.MethodGet, id + "/messages"},
				{http.MethodPatch, id + "/read"},
				{http.MethodDelete, id},
			} {
				dmCall(t, s, partyActor{}, tc.method, tc.suffix, "", 404)
			}
		})
	}
}

type dmItem struct {
	ID     string            `json:"id"`
	Peer   events.ChatSender `json:"peer"`
	Left   bool              `json:"peer_left"`
	Unread int               `json:"unread_count"`
}

func dmCall(t *testing.T, s identityServer, a partyActor, method, path, body string, status int) result {
	t.Helper()
	r, _ := s.send(t, method, dmRooms+path, randomIP(), a.token, body)
	require.Equal(t, status, r.status, string(r.body))
	return r
}

func dmOpen(t *testing.T, s identityServer, a, b partyActor) dmItem {
	t.Helper()
	r := dmCall(t, s, a, http.MethodPost, "", fmt.Sprintf(`{"character_id":%q}`, b.characterID), 200)
	var room dmItem
	r.decode(t, &room)
	require.NotEmpty(t, room.ID)
	require.NotContains(t, string(r.body), "account_id")
	return room
}

func dmList(t *testing.T, s identityServer, a partyActor) []dmItem {
	t.Helper()
	r := dmCall(t, s, a, http.MethodGet, "", "", 200)
	var list struct{ Items []dmItem }
	r.decode(t, &list)
	require.NotNil(t, list.Items)
	return list.Items
}

func TestDirectMessageLimits(t *testing.T) {
	s := newDMServer(t)
	a, b := s.member(t, "LIMITA", 60), s.member(t, "LIMITB", 70)
	other := s.member(t, "LIMITA", 60)
	require.NotEqual(t, a.token, other.token)
	party, _ := s.createParty(t, a, createBody(a.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	room := dmOpen(t, s, a, b)
	target := "direct:" + room.ID
	chat := dialTestWS(t, s.srv, a.token)
	direct := dialTestWS(t, s.srv, other.token)
	for range 4 {
		require.Equal(t, "ack", sendChat(t, chat, realtime.PartyChatRoom(party.ID), uuid.NewString(), "隊聊").Op)
	}
	body := strings.Repeat("字", 2000)
	require.Equal(t, "ack", sendChat(t, direct, target, uuid.NewString(), body).Op)
	require.Equal(t, "REQUEST_RATE_LIMITED", sendChat(t, direct, target, uuid.NewString(), "超過額度").Code)
	require.Equal(t, "REQUEST_RATE_LIMITED", sendChat(t, chat, realtime.PartyChatRoom(party.ID), uuid.NewString(), "隊聊").Code)
	s.clk.Advance(5 * time.Second)
	require.Equal(t, "MESSAGING_CHAT_MESSAGE_TOO_LONG", sendChat(t, direct, target, uuid.NewString(), body+"字").Code)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reply := dmWSCall(t, ctx, direct, map[string]string{
		"op": "chat.send", "ref": "mixed", "room": target, "client_msg_id": uuid.NewString(),
		"body": "文字", "body_html": "<p>文字</p>",
	})
	require.Equal(t, "REQUEST_VALIDATION_FAILED", reply.Code)
	history := s.lifecycleHistory(t, b, room.ID)
	require.Len(t, history, 1)
	require.Equal(t, body, history[0].Body)
	require.Len(t, s.partyMessages(t, a, party.ID), 4)
	// 建房和成功發言各通知雙方，拒絕的發言不產生清單事件。
	var n int
	require.NoError(t, s.pool.QueryRow(ctx, "SELECT count(*) FROM platform.outbox_events WHERE type='direct.room_changed'").Scan(&n))
	require.Equal(t, 4, n)
}

func TestDirectRoomConversation(t *testing.T) {
	s := newDMServer(t)
	a, b, c := s.member(t, "DMPLAYER", 71), s.guestActor(t), s.member(t, "DMOTHER", 66)
	startGatewayAndOutbox(t, s.container, true)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dmCall(t, s, partyActor{}, http.MethodGet, "", "", 401)
	dmCall(t, s, a, http.MethodPost, "", fmt.Sprintf(`{"character_id":%q}`, a.characterID), 400)
	room := dmOpen(t, s, a, b)
	require.Equal(t, b.characterID, room.Peer.ID)
	require.Equal(t, room.ID, dmOpen(t, s, b, a).ID)
	require.Equal(t, []dmItem{room}, dmList(t, s, a))
	path := "/" + room.ID
	dmCall(t, s, c, http.MethodGet, path+"/messages", "", 404)
	dmCall(t, s, c, http.MethodDelete, path, "", 404)
	ar, br, other := dialTestWS(t, s.srv, a.token), dialTestWS(t, s.srv, b.token), dialTestWS(t, s.srv, c.token)
	target := "direct:" + room.ID
	sub := map[string]string{"op": "subscribe", "ref": "join", "room": target}
	require.Equal(t, "ack", dmWSCall(t, ctx, br, sub).Op)
	require.NotEmpty(t, dmWSCall(t, ctx, other, sub).Code)
	msg := map[string]string{"op": "chat.send", "room": target, "ref": "hi", "client_msg_id": uuid.NewString(), "body": "  私訊  "}
	require.NotEmpty(t, dmWSCall(t, ctx, other, msg).Code)
	ack := dmWSCall(t, ctx, ar, msg)
	require.Equal(t, "ack", ack.Op, ack.Code)
	ev := readWSUntil(t, br, func(e realtime.WireEvent) bool { return e.Type == "chat.message_created" })
	require.Equal(t, target, ev.Room)
	var got events.ChatMessageCreated
	require.NoError(t, json.Unmarshal(ev.Data, &got))
	require.Equal(t, a.characterID, got.Sender.ID)
	require.Equal(t, msg["body"], got.Body)
	s.clk.Advance(6 * time.Second)
	require.JSONEq(t, string(ack.Data), string(dmWSCall(t, ctx, ar, msg).Data))
	require.Equal(t, 1, dmList(t, s, b)[0].Unread)
	require.Zero(t, dmList(t, s, a)[0].Unread)
	var history struct{ Items []events.ChatMessageCreated }
	dmCall(t, s, b, http.MethodGet, path+"/messages", "", 200).decode(t, &history)
	require.Equal(t, []events.ChatMessageCreated{got}, history.Items)
	dmCall(t, s, b, http.MethodPatch, path+"/read", fmt.Sprintf(`{"message_id":%q}`, got.MessageID), 204)
	require.Zero(t, dmList(t, s, b)[0].Unread)
	require.Equal(t, "ack", dmWSCall(t, ctx, ar, sub).Op)
	dmCall(t, s, a, http.MethodDelete, path, "", 204)
	dmCall(t, s, a, http.MethodDelete, path, "", 204)
	require.Empty(t, dmList(t, s, a))
	require.True(t, dmList(t, s, b)[0].Left)
	dmCall(t, s, a, http.MethodGet, path+"/messages", "", 404)
	dmCall(t, s, b, http.MethodGet, path+"/messages", "", 200).decode(t, &history)
	require.Len(t, history.Items, 1)
	msg["client_msg_id"] = uuid.NewString()
	require.Equal(t, "MESSAGING_DIRECT_CLOSED", dmWSCall(t, ctx, br, msg).Code)
	require.NotEmpty(t, dmWSCall(t, ctx, ar, sub).Code)
	dmCall(t, s, b, http.MethodDelete, path, "", 204)
	require.Empty(t, dmList(t, s, b))
	dmCall(t, s, b, http.MethodPost, "", fmt.Sprintf(`{"character_id":%q}`, a.characterID), 409)
}

// 個人房間的清單通知與確認可能交錯到達，確認只依相同的 ref 配對。
func dmWSCall(t *testing.T, ctx context.Context, ws *websocket.Conn, req map[string]string) lobbyWSReply {
	t.Helper()
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	require.NoError(t, ws.Write(ctx, websocket.MessageText, raw))
	for {
		_, data, err := ws.Read(ctx)
		require.NoError(t, err)
		var reply lobbyWSReply
		require.NoError(t, json.Unmarshal(data, &reply))
		if reply.Ref != "" {
			require.Equal(t, req["ref"], reply.Ref)
			return reply
		}
		var event realtime.WireEvent
		require.NoError(t, json.Unmarshal(data, &event))
		require.Contains(t, []string{"direct.room_changed", "subscription.revoked", "chat.message_created"}, event.Type)
	}
}
