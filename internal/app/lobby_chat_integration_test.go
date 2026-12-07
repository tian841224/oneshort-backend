//go:build integration

// 用途：從 HTTP 與 WebSocket 驗證大廳聊天、角色資格與歷史保留。

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestLobbyChatHistoryStartsEmpty(t *testing.T) {
	_, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv}
	res, _ := s.send(t, http.MethodGet, "/lobby/messages", randomIP(), "", "")
	require.Equal(t, http.StatusOK, res.status, string(res.body))
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(res.body))
}

func TestLobbyChatSendAndRead(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv}
	clk := c.Clock.(*testkit.Clock)
	startGatewayAndOutbox(t, c, false)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	require.Eventually(t, func() bool {
		n, err := c.Redis.PubSubNumSub(ctx, realtime.EventsChannel).Result()
		return err == nil && n[realtime.EventsChannel] > 0
	}, 5*time.Second, 25*time.Millisecond)

	token := s.guest(t)
	sender := dialTestWS(t, srv, token)
	reader := dialTestWS(t, srv, "")
	req := func(ref, id, body string) map[string]string {
		return map[string]string{"op": "chat.send", "room": "lobby", "ref": ref, "client_msg_id": id, "body": body}
	}
	key := uuid.Must(uuid.NewV7()).String()
	require.Equal(t, "ACCESS_SESSION_REQUIRED", lobbyWSCall(t, ctx, reader, req("anon", key, "嗨")).Code)
	require.Equal(t, "ack", lobbyWSCall(t, ctx, reader, map[string]string{
		"op": "subscribe", "room": "lobby", "ref": "sub",
	}).Op)

	ack := lobbyWSCall(t, ctx, sender, req("send", key, "  <你好>  "))
	require.Equal(t, "ack", ack.Op)
	var ackData struct {
		MessageID string    `json:"message_id"`
		CreatedAt time.Time `json:"created_at"`
	}
	require.NoError(t, json.Unmarshal(ack.Data, &ackData))
	require.NotEmpty(t, ackData.MessageID)

	ev := readWSUntil(t, reader, func(event realtime.WireEvent) bool { return event.Type == "chat.message_created" })
	require.Equal(t, ackData.MessageID, ev.ID)
	require.Equal(t, "lobby", ev.Room)
	var message events.ChatMessageCreated
	require.NoError(t, json.Unmarshal(ev.Data, &message))
	require.Equal(t, "  <你好>  ", message.Body)
	require.NotEqual(t, uuid.Nil, message.Sender.ID)
	require.NotEmpty(t, message.Sender.Name)

	throttled := lobbyWSCall(t, ctx, sender, req("throttled", key, "嗨"))
	require.Equal(t, "REQUEST_RATE_LIMITED", throttled.Code)
	require.Equal(t, 5, throttled.RetryAfter)
	clk.Advance(6 * time.Second)
	repeated := lobbyWSCall(t, ctx, sender, req("retry", key, "  <你好>  "))
	require.Equal(t, "ack", repeated.Op)
	require.JSONEq(t, string(ack.Data), string(repeated.Data))
	clk.Advance(6 * time.Second)
	conflict := lobbyWSCall(t, ctx, sender, req("changed", key, "不同內容"))
	require.Equal(t, "MESSAGING_CHAT_CLIENT_ID_CONFLICT", conflict.Code)
	require.Empty(t, conflict.Data)
	other := dialTestWS(t, srv, s.guest(t))
	conflict = lobbyWSCall(t, ctx, other, req("other", key, "  <你好>  "))
	require.Equal(t, "MESSAGING_CHAT_CLIENT_ID_CONFLICT", conflict.Code)
	require.Empty(t, conflict.Data)
	blank := lobbyWSCall(t, ctx, sender, req("blank", uuid.Must(uuid.NewV7()).String(), " \t\n "))
	require.Equal(t, "ack", blank.Op)
	require.Empty(t, blank.Data)

	_, err := c.Pool.Exec(ctx, "UPDATE identity.characters SET name = '新暱稱' WHERE id = $1", message.Sender.ID)
	require.NoError(t, err)
	res, _ := s.send(t, http.MethodGet, "/lobby/messages", randomIP(), "", "")
	require.Equal(t, http.StatusOK, res.status, string(res.body))
	var history struct {
		Items []events.ChatMessageCreated `json:"items"`
	}
	res.decode(t, &history)
	require.Len(t, history.Items, 1)
	require.Equal(t, "新暱稱", history.Items[0].Sender.Name)
	require.Equal(t, ackData.MessageID, history.Items[0].MessageID)
	require.Equal(t, message.Body, history.Items[0].Body)

	require.Equal(t, "ack", lobbyWSCall(t, ctx, reader, map[string]string{
		"op": "unsubscribe", "room": "lobby", "ref": "unsub",
	}).Op)
}

func TestLobbyChatRoleAndRetention(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	now := c.Clock.Now()
	result, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"LOBBY25","pin":"1234","name":"角色","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, result.status, string(result.body))
	member := dialTestWS(t, srv, cookies[0].Value)
	var body struct {
		Account   struct{ ID uuid.UUID }
		Character struct{ ID uuid.UUID }
	}
	result.decode(t, &body)
	_, err := c.Pool.Exec(ctx, "UPDATE identity.sessions SET current_character_id = NULL WHERE account_id = $1", body.Account.ID)
	require.NoError(t, err)
	require.Equal(t, "IDENTITY_CURRENT_CHARACTER_REQUIRED", lobbyWSCall(t, ctx, member, map[string]string{
		"op": "chat.send", "room": "lobby", "ref": "missing", "client_msg_id": uuid.Must(uuid.NewV7()).String(), "body": "你好",
	}).Code)

	_, err = c.Pool.Exec(ctx, `
		INSERT INTO messaging.chat_messages (channel_type, sender_character_id, client_msg_id, body, created_at)
		SELECT 'LOBBY', $1, gen_random_uuid(), num::text, $2::timestamptz + num * interval '1 second'
		FROM generate_series(1, 101) AS num;
	`, body.Character.ID, now.Add(-time.Hour))
	require.NoError(t, err)
	_, err = c.Pool.Exec(ctx, `
		INSERT INTO messaging.chat_messages (channel_type, sender_character_id, client_msg_id, body, created_at)
		VALUES ('LOBBY', $1, gen_random_uuid(), '過期', $2)
	`, body.Character.ID, now.Add(-24*time.Hour))
	require.NoError(t, err)
	res, _ := s.send(t, http.MethodGet, "/lobby/messages", randomIP(), "", "")
	require.Equal(t, http.StatusOK, res.status, string(res.body))
	var history struct {
		Items      []events.ChatMessageCreated `json:"items"`
		NextCursor *string                     `json:"next_cursor"`
	}
	res.decode(t, &history)
	require.Len(t, history.Items, 100)
	require.Nil(t, history.NextCursor)
	require.Equal(t, "2", history.Items[0].Body)
	require.Equal(t, "101", history.Items[99].Body)

	for _, job := range c.Jobs() {
		if job.Name == "messaging.chat-retention" {
			require.NoError(t, job.Run(ctx, now))
		}
	}
	var remaining int
	require.NoError(t, c.Pool.QueryRow(ctx, "SELECT count(*) FROM messaging.chat_messages").Scan(&remaining))
	require.Equal(t, 101, remaining)
}

type lobbyWSReply struct {
	Op         string
	Ref        string
	Code       string
	Data       json.RawMessage
	RetryAfter int `json:"retry_after"`
}

func lobbyWSCall(t *testing.T, ctx context.Context, c *websocket.Conn, request map[string]string) lobbyWSReply {
	t.Helper()
	raw, err := json.Marshal(request)
	require.NoError(t, err)
	require.NoError(t, c.Write(ctx, websocket.MessageText, raw))
	_, raw, err = c.Read(ctx)
	require.NoError(t, err)
	var reply lobbyWSReply
	require.NoError(t, json.Unmarshal(raw, &reply))
	require.Equal(t, request["ref"], reply.Ref)
	return reply
}
