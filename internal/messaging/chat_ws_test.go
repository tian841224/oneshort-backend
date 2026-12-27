// 用途：驗證聊天房間的限流分類、重送識別碼與各房間的本文格式。

package messaging_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestGuildChatRequestValidation(t *testing.T) {
	op := (&messaging.Module{}).ClientOps()[0]
	p := principal.Principal{Kind: principal.KindMember, AccountID: uuid.New(), SessionID: uuid.New()}
	room, key := realtime.GuildRoom(uuid.New()), uuid.NewString()
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"缺少識別碼", map[string]any{"body_html": "集合"}},
		{"錯誤識別碼", map[string]any{"client_msg_id": "abc", "body_html": "集合"}},
		{"缺少本文", map[string]any{"client_msg_id": key}},
		{"錯誤型別", map[string]any{"client_msg_id": key, "body_html": 7}},
		{"空值", map[string]any{"client_msg_id": key, "body_html": nil}},
		{"無可見文字", map[string]any{"client_msg_id": key, "body_html": "<p>&nbsp;</p>"}},
		{"純文字空白", map[string]any{"client_msg_id": key, "body": " "}},
		{"混帶純文字", map[string]any{"client_msg_id": key, "body_html": "集合", "body": "集合"}},
		{"混帶空值", map[string]any{"client_msg_id": key, "body_html": "集合", "body": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.fields["room"] = room
			raw, err := json.Marshal(tc.fields)
			require.NoError(t, err)
			require.Equal(t, ratelimit.ChatGuild, op.RateLimitClass(raw))
			ack, err := op.Handle(t.Context(), p, raw)
			testkit.RequireCode(t, err, "REQUEST_VALIDATION_FAILED")
			require.Empty(t, ack)
		})
	}
	for _, target := range []string{room + ":officers", realtime.GuildRoom(uuid.Nil), "guild:bad", "lobby", realtime.PartyChatRoom(uuid.New())} {
		raw, err := json.Marshal(map[string]string{"room": target, "client_msg_id": key, "body_html": "集合"})
		require.NoError(t, err)
		ack, err := op.Handle(t.Context(), p, raw)
		testkit.RequireCode(t, err, "REQUEST_VALIDATION_FAILED")
		require.Empty(t, ack)
	}
}

func TestPartyChatRequestValidation(t *testing.T) {
	op := (&messaging.Module{}).ClientOps()[0]
	actor := principal.Principal{Kind: principal.KindMember, AccountID: uuid.New(), SessionID: uuid.New()}
	partyID := uuid.New()
	room, id := realtime.PartyChatRoom(partyID), uuid.NewString()
	for _, tc := range []struct {
		name  string
		req   map[string]any
		class ratelimit.Class
	}{
		{"隊伍狀態房", map[string]any{"room": realtime.PartyRoom(partyID), "client_msg_id": id, "body": "訊息"}, ratelimit.ChatLobby},
		{"未知後綴", map[string]any{"room": room + ":chat", "client_msg_id": id, "body": "訊息"}, ratelimit.ChatLobby},
		{"錯誤隊伍編號", map[string]any{"room": "party:abc:chat", "client_msg_id": id, "body": "訊息"}, ratelimit.ChatLobby},
		{"空隊伍編號", map[string]any{"room": realtime.PartyChatRoom(uuid.Nil), "client_msg_id": id, "body": "訊息"}, ratelimit.ChatLobby},
		{"缺少識別碼", map[string]any{"room": room, "body": "訊息"}, ratelimit.ChatParty},
		{"錯誤識別碼", map[string]any{"room": room, "client_msg_id": "abc", "body": "訊息"}, ratelimit.ChatParty},
		{"缺少本文", map[string]any{"room": room, "client_msg_id": id}, ratelimit.ChatParty},
		{"本文型別錯誤", map[string]any{"room": room, "client_msg_id": id, "body": 123}, ratelimit.ChatParty},
		{"本文為空值", map[string]any{"room": room, "client_msg_id": id, "body": nil}, ratelimit.ChatParty},
		{"混入 HTML 欄位", map[string]any{"room": room, "client_msg_id": id, "body": "訊息", "body_html": "訊息"}, ratelimit.ChatParty},
		{"空白本文缺少識別碼", map[string]any{"room": room, "body": " "}, ratelimit.ChatParty},
		{"空白本文識別碼為零", map[string]any{"room": room, "client_msg_id": uuid.Nil, "body": " "}, ratelimit.ChatParty},
		{"空白本文混入 HTML 欄位", map[string]any{"room": room, "client_msg_id": id, "body": " ", "body_html": nil}, ratelimit.ChatParty},
		{"大廳錯誤識別碼", map[string]any{"room": "lobby", "client_msg_id": "abc", "body": "訊息"}, ratelimit.ChatLobby},
		{"大廳空白本文缺少識別碼", map[string]any{"room": "lobby", "body": " "}, ratelimit.ChatLobby},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.req)
			require.NoError(t, err)
			require.Equal(t, tc.class, op.RateLimitClass(raw))
			ack, err := op.Handle(t.Context(), actor, raw)
			testkit.RequireCode(t, err, "REQUEST_VALIDATION_FAILED")
			require.Empty(t, ack)
		})
	}
	t.Run("房間先於錯誤識別碼", func(t *testing.T) {
		raw := json.RawMessage(`{"room":"` + room + `","client_msg_id":"abc","body":"訊息"}`)
		require.Equal(t, ratelimit.ChatParty, op.RateLimitClass(raw))
		ack, err := op.Handle(t.Context(), actor, raw)
		testkit.RequireCode(t, err, "REQUEST_VALIDATION_FAILED")
		require.Empty(t, ack)
	})
	for _, tc := range []struct {
		name  string
		room  string
		class ratelimit.Class
	}{
		{"隊聊", room, ratelimit.ChatParty},
		{"大廳", "lobby", ratelimit.ChatLobby},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := map[string]string{"room": tc.room, "client_msg_id": id, "body": "訊息"}
			raw, err := json.Marshal(req)
			require.NoError(t, err)
			require.Equal(t, tc.class, op.RateLimitClass(raw))

			req["body"] = " \t\n "
			raw, err = json.Marshal(req)
			require.NoError(t, err)
			require.Empty(t, op.RateLimitClass(raw))
			ack, err := op.Handle(t.Context(), actor, raw)
			require.NoError(t, err)
			require.Empty(t, ack)
		})
	}
}

func TestChatMentionRequestValidation(t *testing.T) {
	op := (&messaging.Module{}).ClientOps()[0]
	actor := principal.Principal{Kind: principal.KindMember, AccountID: uuid.New(), SessionID: uuid.New()}
	party, direct := realtime.PartyChatRoom(uuid.New()), "direct:"+uuid.NewString()
	guild := realtime.GuildRoom(uuid.New())
	for _, tc := range []struct {
		name        string
		room, field string
		body        string
		mention     any
		class       ratelimit.Class
	}{
		{"公會房帶對象", guild, "body_html", "集合", uuid.New(), ratelimit.ChatGuild},
		{"公會房帶空值", guild, "body_html", "集合", nil, ratelimit.ChatGuild},
		{"私訊房帶對象", direct, "body", "訊息", uuid.New(), ratelimit.ChatParty},
		{"私訊房空白本文帶對象", direct, "body", " ", uuid.New(), ratelimit.ChatParty},
		{"大廳帶空值", "lobby", "body", "訊息", nil, ratelimit.ChatLobby},
		{"大廳空白本文帶空值", "lobby", "body", " ", nil, ratelimit.ChatLobby},
		{"大廳帶錯誤編號", "lobby", "body", "訊息", "abc", ratelimit.ChatLobby},
		{"隊聊帶錯誤型別", party, "body", "訊息", 7, ratelimit.ChatParty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"room": tc.room, "client_msg_id": uuid.New(), tc.field: tc.body, "mention_character_id": tc.mention,
			})
			require.NoError(t, err)
			require.Equal(t, tc.class, op.RateLimitClass(raw))
			ack, err := op.Handle(t.Context(), actor, raw)
			testkit.RequireCode(t, err, "REQUEST_VALIDATION_FAILED")
			require.Empty(t, ack)
		})
	}
	for _, room := range []string{"lobby", party} {
		raw, err := json.Marshal(map[string]any{
			"room": room, "client_msg_id": uuid.New(), "body": " \t ", "mention_character_id": uuid.New(),
		})
		require.NoError(t, err)
		require.Empty(t, op.RateLimitClass(raw))
		ack, err := op.Handle(t.Context(), actor, raw)
		require.NoError(t, err)
		require.Empty(t, ack)
	}
}

func TestChatSenderRequestValidation(t *testing.T) {
	op := (&messaging.Module{}).ClientOps()[0]
	actor := principal.Principal{Kind: principal.KindMember, AccountID: uuid.New(), SessionID: uuid.New()}
	party, direct, guild := realtime.PartyChatRoom(uuid.New()), "direct:"+uuid.NewString(), realtime.GuildRoom(uuid.New())
	for _, tc := range []struct {
		name        string
		room, field string
		body        string
		sender      any
		class       ratelimit.Class
	}{
		{"大廳帶空值", "lobby", "body", "訊息", nil, ratelimit.ChatLobby},
		{"大廳空白本文帶空值", "lobby", "body", " ", nil, ratelimit.ChatLobby},
		{"隊聊帶錯誤編號", party, "body", "訊息", "abc", ratelimit.ChatParty},
		{"公會房帶錯誤型別", guild, "body_html", "集合", 7, ratelimit.ChatGuild},
		{"公會房帶空值", guild, "body_html", "集合", nil, ratelimit.ChatGuild},
		{"私訊房帶角色", direct, "body", "訊息", uuid.New(), ratelimit.ChatParty},
		{"私訊房空白本文帶角色", direct, "body", " ", uuid.New(), ratelimit.ChatParty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"room": tc.room, "client_msg_id": uuid.New(), tc.field: tc.body, "sender_character_id": tc.sender,
			})
			require.NoError(t, err)
			require.Equal(t, tc.class, op.RateLimitClass(raw))
			ack, err := op.Handle(t.Context(), actor, raw)
			testkit.RequireCode(t, err, "REQUEST_VALIDATION_FAILED")
			require.Empty(t, ack)
		})
	}
	for _, room := range []string{"lobby", party} {
		raw, err := json.Marshal(map[string]any{
			"room": room, "client_msg_id": uuid.New(), "body": " \t ", "sender_character_id": uuid.New(),
		})
		require.NoError(t, err)
		require.Empty(t, op.RateLimitClass(raw))
		ack, err := op.Handle(t.Context(), actor, raw)
		require.NoError(t, err)
		require.Empty(t, ack)
	}
}
