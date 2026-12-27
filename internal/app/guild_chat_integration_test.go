//go:build integration

// 用途：從 WebSocket 與 HTTP 驗證公會聊天的發言資格、重送和歷史範圍。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type guildChatPage struct {
	Items []struct {
		BodyHTML string `json:"body_html"`
	} `json:"items"`
	Next *string `json:"next_cursor"`
}

func (s identityServer) guildMessages(t *testing.T, actor partyActor, path, query string) guildChatPage {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodGet, path+"/messages"+query, "", http.StatusOK)
	var page guildChatPage
	r.decode(t, &page)
	require.NotNil(t, page.Items)
	return page
}

func sendGuildChat(t *testing.T, ws *websocket.Conn, room, key, html string) lobbyWSReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return lobbyWSCall(t, ctx, ws, map[string]string{
		"op": "chat.send", "ref": "send", "room": room, "client_msg_id": key, "body_html": html,
	})
}

func TestGuildChat_SendAndRead(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GCLDR", 80)
	member := s.member(t, "GCMEM", 70)
	path := s.membershipGuild(t, leader, `{"name":"聊天公會","join_mode":"OPEN"}`)
	room := "guild:" + strings.TrimPrefix(path, "/guilds/")
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	reader := dialTestWS(t, s.srv, leader.token)
	require.Equal(t, "ack", subscribeRoom(t, reader, realtime.RoomPartiesPublic).Op)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, reader, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	require.Equal(t, "ack", subscribeRoom(t, reader, room).Op)
	require.Equal(t, "ack", subscribeRoom(t, reader, room+":officers").Op)
	require.Equal(t, "ack", subscribeRoom(t, reader, realtime.RoomLobby).Op)

	// 分開收發，避免把發言回覆與同一帳號收到的房間事件混在一起。
	leavingReader := dialTestWS(t, s.srv, member.token)
	require.Equal(t, "ack", subscribeRoom(t, leavingReader, realtime.RoomPartiesPublic).Op)
	require.Equal(t, "ack", subscribeRoom(t, leavingReader, room).Op)
	sender := dialTestWS(t, s.srv, member.token)
	leaderSender := dialTestWS(t, s.srv, leader.token)
	const raw = `<p class="intro">公會<strong>集合</strong></p>`
	const clean = "<p>公會<strong>集合</strong></p>"
	key := uuid.NewString()
	ack := sendGuildChat(t, sender, room, key, raw)
	require.Equal(t, "ack", ack.Op, ack.Code)
	ev := readWSUntil(t, reader, func(e realtime.WireEvent) bool {
		require.NotEqual(t, "guild.chat", e.Type)
		return e.Type == "chat.message_created"
	})
	require.Equal(t, room, ev.Room)
	require.Regexp(t, "^[1-9][0-9]*$", ev.ID)
	created := s.clk.Now().UTC().Format(time.RFC3339Nano)
	require.JSONEq(t, fmt.Sprintf(`{"message_id":%q,"created_at":%q}`, ev.ID, created), string(ack.Data))
	want := fmt.Sprintf(`{"message_id":%q,"created_at":%q,"body_html":%q,"sender":{"id":%q,"player_code":%q,"name":"玩家GCMEM","job_class_id":100,"level":70}}`,
		ev.ID, created, clean, member.characterID, s.playerCode(t, member.characterID))
	// 事件與大廳、隊伍共用格式，公會訊息的 mention 固定是 null。
	wantEvent := strings.Replace(want, `{"message_id"`, `{"mention":null,"message_id"`, 1)
	require.JSONEq(t, wantEvent, string(ev.Data))
	received := readWSUntil(t, leavingReader, func(e realtime.WireEvent) bool { return e.Type == "chat.message_created" })
	require.Equal(t, ev.ID, received.ID)
	require.Equal(t, room, received.Room)
	require.JSONEq(t, wantEvent, string(received.Data))
	s.requireGuildCount(t, 1, `SELECT count(*) FROM messaging.chat_messages
		WHERE client_msg_id=$1 AND body IS NULL AND body_html=$2
		  AND body_html_sha256=sha256(convert_to($3, 'UTF8'))`, key, clean, raw)
	p, err := s.container.Identity.Resolve(t.Context(), member.token)
	require.NoError(t, err)
	input, err := json.Marshal(map[string]string{"room": room, "client_msg_id": key, "body_html": raw})
	require.NoError(t, err)
	var retries [4]json.RawMessage
	errs := testkit.RunConcurrently(len(retries), func(i int) error {
		reply, err := s.container.Messaging.ClientOps()[0].Handle(t.Context(), p, input)
		retries[i] = reply
		return err
	})
	for i, err := range errs {
		require.NoError(t, err)
		require.JSONEq(t, string(ack.Data), string(retries[i]))
	}
	for _, reply := range []lobbyWSReply{
		sendGuildChat(t, sender, room, key, clean),
		sendGuildChat(t, leaderSender, room, key, raw),
		sendChat(t, sender, "lobby", key, raw),
	} {
		require.Equal(t, "MESSAGING_CHAT_CLIENT_ID_CONFLICT", reply.Code)
		require.Empty(t, reply.Data)
	}
	alt := s.leaveAlt(t, member)
	switchTo := func(actor partyActor) {
		t.Helper()
		s.membershipRequest(t, member, http.MethodPatch, "/me/session",
			fmt.Sprintf(`{"current_character_id":%q}`, actor.characterID), http.StatusOK)
	}
	switchTo(alt)
	require.Equal(t, "MESSAGING_CHAT_CLIENT_ID_CONFLICT", sendGuildChat(t, sender, room, key, raw).Code)
	switchTo(member)
	_, err = s.pool.Exec(t.Context(), "UPDATE identity.characters SET name = '新名稱' WHERE id = $1", member.characterID)
	require.NoError(t, err)
	r := s.membershipRequest(t, leader, http.MethodGet, path+"/messages", "", http.StatusOK)
	require.JSONEq(t, `{"items":[`+strings.Replace(want, "玩家GCMEM", "新名稱", 1)+`],"next_cursor":null}`, string(r.body))

	s.membershipRequest(t, member, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
	readWSUntil(t, sender, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
	revoked := readWSUntil(t, leavingReader, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
	var revocation realtime.SubscriptionRevoked
	require.NoError(t, json.Unmarshal(revoked.Data, &revocation))
	require.True(t, revocation.Matches(room))
	require.Equal(t, "ACCESS_FORBIDDEN", sendGuildChat(t, sender, room, key, raw).Code)
	require.Equal(t, "ACCESS_FORBIDDEN", sendGuildChat(t, sender, room, uuid.NewString(), raw).Code)
	s.membershipRequest(t, member, http.MethodGet, path+"/messages", "", http.StatusNotFound)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM messaging.chat_messages")

	next := sendGuildChat(t, leaderSender, room, uuid.NewString(), "離會後")
	require.Equal(t, "ack", next.Op, next.Code)
	after := readWSUntil(t, reader, func(e realtime.WireEvent) bool {
		require.NotEqual(t, "guild.chat", e.Type)
		return e.Type == "chat.message_created"
	})
	require.Equal(t, room, after.Room)
	require.NotEqual(t, ev.ID, after.ID)
	require.JSONEq(t, fmt.Sprintf(`{"message_id":%q,"created_at":%q}`, after.ID, created), string(next.Data))
	noChatUntilMarker := func(t *testing.T, conn *websocket.Conn, target string) {
		t.Helper()
		marker := uuid.NewString()
		s.container.Publisher.PublishDirect(t.Context(), realtime.DirectEvent{ID: marker, Room: target, Type: "test.marker"})
		readWSUntil(t, conn, func(e realtime.WireEvent) bool {
			require.NotContains(t, []string{"chat.message_created", "guild.chat"}, e.Type)
			return e.ID == marker
		})
	}
	noChatUntilMarker(t, leavingReader, realtime.RoomPartiesPublic)

	t.Run("內文含零字元不寫入也不推播", func(t *testing.T) {
		key := uuid.NewString()
		reply := sendGuildChat(t, leaderSender, room, key, "<p>明天\x00集合</p>")
		require.Equal(t, "REQUEST_VALIDATION_FAILED", reply.Code)
		require.Empty(t, reply.Data)
		s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.chat_messages WHERE client_msg_id=$1", key)
		noChatUntilMarker(t, reader, room)
	})

	t.Run("發言等候職務鎖期間失去資格", func(t *testing.T) {
		s.joinGuildAs(t, member, path, "{}", "JOINED")
		ctx := t.Context()
		tx, err := s.pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = testkit.Rollback(tx) }()
		guildID := strings.TrimPrefix(path, "/guilds/")
		var blocker int
		require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM guild.guilds WHERE id=$1 FOR SHARE", guildID).Scan(&blocker))
		_, err = tx.Exec(ctx, "DELETE FROM guild.guild_members WHERE guild_id=$1 AND account_id=$2", guildID, p.AccountID)
		require.NoError(t, err)
		payload, err := json.Marshal(map[string]string{"room": room, "client_msg_id": uuid.NewString(), "body_html": "不應送出"})
		require.NoError(t, err)
		finished := make(chan error, 1)
		go func() {
			_, err := s.container.Messaging.ClientOps()[0].Handle(ctx, p, payload)
			finished <- err
		}()
		s.waitForPartyQueryLock(t, blocker, "guild.guild_members")
		require.NoError(t, tx.Commit(ctx))
		testkit.RequireCode(t, waitForChatResult(t, finished), "ACCESS_FORBIDDEN")
	})
	noChatUntilMarker(t, reader, room)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type IN ('chat.message_created', 'guild.chat')")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications")
	s.requireGuildCount(t, 2, "SELECT count(*) FROM messaging.chat_messages")
}

func TestGuildChat_History(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GCHIS", 80)
	member := s.member(t, "GCLATE", 60)
	path := s.membershipGuild(t, leader, `{"name":"歷史公會","join_mode":"OPEN"}`)
	history := path + "/messages"
	r := s.membershipRequest(t, leader, http.MethodGet, history, "", http.StatusOK)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	s.membershipRequest(t, partyActor{}, http.MethodGet, history, "", http.StatusUnauthorized)
	s.membershipRequest(t, s.guestActor(t), http.MethodGet, history, "", http.StatusForbidden)
	r = s.membershipRequest(t, member, http.MethodGet, history, "", http.StatusNotFound)
	require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)
	for _, query := range []string{"?limit=0", "?limit=101", "?cursor=bad"} {
		r := s.membershipRequest(t, leader, http.MethodGet, history+query, "", http.StatusBadRequest)
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	}

	id := strings.TrimPrefix(path, "/guilds/")
	now := s.clk.Now()
	ctx := t.Context()
	migrator, err := db.NewMigrator(s.pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, migrator.Close()) })
	// 舊版尚無註冊帳號與玩家代碼，本案例的測試資料須先還原成當時的資料形態。
	_, err = s.pool.Exec(ctx, `UPDATE identity.characters SET player_code = NULL WHERE id IN ($1, $2)`, leader.characterID, member.characterID)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `UPDATE identity.accounts SET account_name = NULL, pin_hash = NULL WHERE account_name IS NOT NULL`)
	require.NoError(t, err)
	require.NoError(t, migrator.DownTo(ctx, 20261214115144))
	key := uuid.NewString()
	const old = `<p class="old">尚未加入</p>`
	_, err = s.pool.Exec(ctx, `INSERT INTO messaging.chat_messages
		(channel_type, channel_id, sender_character_id, client_msg_id, body_html, created_at)
		VALUES ('GUILD', $1, $2, $3, $4, $5), ('GUILD', $1, $2, gen_random_uuid(), '<p>&nbsp;</p>', $5)`,
		id, leader.characterID, key, old, now.Add(-7*24*time.Hour+time.Microsecond))
	require.NoError(t, err)
	require.NoError(t, migrator.Up(ctx))
	ws := dialTestWS(t, s.srv, leader.token)
	for _, body := range []string{old, "<p>尚未加入</p>"} {
		reply := sendGuildChat(t, ws, "guild:"+id, key, body)
		require.Equal(t, "MESSAGING_CHAT_CLIENT_ID_CONFLICT", reply.Code)
		require.Empty(t, reply.Data)
	}
	insert := func(guildID string, n int, at time.Time) {
		t.Helper()
		_, err := s.pool.Exec(t.Context(), `INSERT INTO messaging.chat_messages
			(channel_type, channel_id, sender_character_id, client_msg_id, body_html, body_html_sha256, created_at)
			SELECT 'GUILD', $1, $2, gen_random_uuid(), seq.i::text, sha256(convert_to(seq.i::text,'UTF8')), $3
			FROM generate_series(1, $4::integer) AS seq(i) ORDER BY seq.i`, guildID, leader.characterID, at, n)
		require.NoError(t, err)
	}
	insert(id, 501, now.Add(-7*24*time.Hour))
	insert(uuid.NewString(), 1, now)
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	page := s.guildMessages(t, member, path, "")
	require.Len(t, page.Items, 2)
	require.Equal(t, "<p>尚未加入</p>", page.Items[0].BodyHTML)
	require.Empty(t, page.Items[1].BodyHTML)
	require.Nil(t, page.Next)
	for _, job := range s.container.Jobs() {
		if job.Name == "messaging.chat-retention" {
			require.NoError(t, job.Run(t.Context(), now))
		}
	}
	s.requireGuildCount(t, 2, "SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1", id)

	// 同時建立的訊息依編號排序；第二頁也只能讀到最近一百則以內的資料。
	insert(id, 101, now)
	first := s.guildMessages(t, member, path, "")
	require.Len(t, first.Items, 20)
	require.Equal(t, "82", first.Items[0].BodyHTML)
	require.Equal(t, "101", first.Items[19].BodyHTML)
	require.NotNil(t, first.Next)
	second := s.guildMessages(t, member, path, "?limit=100&cursor="+*first.Next)
	require.Len(t, second.Items, 80)
	require.Equal(t, "2", second.Items[0].BodyHTML)
	require.Equal(t, "81", second.Items[79].BodyHTML)
	require.Nil(t, second.Next)
}

func TestGuildChat_LengthAndRate(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GCLEN", 80)
	path := s.membershipGuild(t, leader, `{"name":"字數公會","join_mode":"OPEN"}`)
	room := "guild:" + strings.TrimPrefix(path, "/guilds/")
	ws := dialTestWS(t, s.srv, leader.token)
	send := func(body string) lobbyWSReply { return sendGuildChat(t, ws, room, uuid.NewString(), body) }
	require.Equal(t, "REQUEST_VALIDATION_FAILED", sendChat(t, ws, room, uuid.NewString(), "錯誤欄位").Code)
	require.Equal(t, "REQUEST_VALIDATION_FAILED", send("<p>&nbsp;</p>").Code)
	require.Equal(t, "MESSAGING_CHAT_MESSAGE_TOO_LONG", send(strings.Repeat("字", 10001)).Code)
	require.Equal(t, "MESSAGING_CHAT_MESSAGE_TOO_LONG", send(strings.Repeat("<p>字</p>", 2500)+"字").Code)
	large := strings.Repeat("字", 10000)
	require.Equal(t, "ack", send(large).Op)
	require.Equal(t, "REQUEST_RATE_LIMITED", send("第六則").Code)
	s.clk.Advance(time.Second)
	require.Equal(t, "ack", send(strings.Repeat("<p>字</p>", 2500)).Op)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM messaging.chat_messages")
	result := s.guildMessages(t, leader, path, "")
	require.Len(t, result.Items, 2)
	require.Equal(t, large, result.Items[0].BodyHTML)
	require.Equal(t, strings.Repeat("<p>字</p>", 2500), result.Items[1].BodyHTML)

	// 註解清洗後不計入 HTML 長度。
	s.clk.Advance(time.Second)
	require.Equal(t, "ack", send(strings.Repeat("<p>字</p>", 2500)+"<!--註解-->").Op)
}
