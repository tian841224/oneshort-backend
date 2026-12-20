//go:build integration

// 用途：驗證多裝置私訊的競爭、退出、分頁、已讀與保留期限。
package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestDirectConcurrentPairAndReplay(t *testing.T) {
	s := newDMServer(t)
	actors := []partyActor{s.member(t, "ROOMAAA", 100), s.member(t, "ROOMBBB", 80)}
	bodies := []string{fmt.Sprintf(`{"character_id":%q}`, actors[1].characterID), fmt.Sprintf(`{"character_id":%q}`, actors[0].characterID)}
	parallel := func(method, path string) {
		t.Helper()
		results := make([]result, 6)
		errs := testkit.RunConcurrently(len(results), func(i int) error {
			body := ""
			if method == http.MethodPost {
				body = bodies[i%2]
			}
			results[i], _ = s.send(t, method, dmRooms+path, randomIP(), actors[i%2].token, body)
			return nil
		})
		var first string
		for i, r := range results {
			require.NoError(t, errs[i])
			if method == http.MethodDelete {
				require.Equal(t, 204, r.status, string(r.body))
				continue
			}
			require.Equal(t, 200, r.status, string(r.body))
			var item dmItem
			r.decode(t, &item)
			require.Equal(t, actors[1-i%2].characterID, item.Peer.ID)
			if i == 0 {
				first = item.ID
				require.NotEmpty(t, first)
			}
			require.Equal(t, first, item.ID)
		}
	}
	parallel(http.MethodPost, "")
	rooms := dmList(t, s, actors[0])
	require.Len(t, rooms, 1)
	key := uuid.NewString()
	replay := func() result { return sendIdem(t, s, http.MethodPost, dmRooms, actors[0].token, key, bodies[0]) }
	require.Equal(t, 200, replay().status)
	require.Equal(t, "true", replay().header.Get("Idempotent-Replayed"))
	parallel(http.MethodDelete, "/"+rooms[0].ID)
	for _, a := range actors {
		require.Empty(t, dmList(t, s, a))
	}
	r := replay()
	require.Equal(t, 409, r.status, string(r.body))
	require.Equal(t, "MESSAGING_DIRECT_CLOSED", problem(t, r).Code)
}

func TestDirectHistoryReadAndRetention(t *testing.T) {
	s := newDMServer(t)
	a, b, c := s.member(t, "SEVENA", 67), s.member(t, "SEVENB", 85), s.member(t, "SEVENC", 87)
	other := dmOpen(t, s, b, c)
	room := dmOpen(t, s, a, b)
	target := "direct:" + room.ID
	ws := dialTestWS(t, s.srv, a.token)
	var ids []string
	for i, body := range []string{"甲", "乙", "丙"} {
		if i > 0 {
			s.clk.Advance(time.Minute)
		}
		ack := sendChat(t, ws, target, uuid.NewString(), body)
		require.Equal(t, "ack", ack.Op, ack.Code)
		var data struct {
			ID string `json:"message_id"`
		}
		require.NoError(t, json.Unmarshal(ack.Data, &data))
		ids = append(ids, data.ID)
	}
	require.Equal(t, 3, dmList(t, s, b)[0].Unread)
	var cards struct {
		Items []dmItem
		Next  string `json:"next_cursor"`
	}
	dmCall(t, s, b, http.MethodGet, "?limit=1", "", 200).decode(t, &cards)
	require.Len(t, cards.Items, 1)
	require.Equal(t, room.ID, cards.Items[0].ID)
	require.NotEmpty(t, cards.Next)
	dmCall(t, s, b, http.MethodGet, "?limit=1&cursor="+url.QueryEscape(cards.Next), "", 200).decode(t, &cards)
	require.Len(t, cards.Items, 1)
	require.Equal(t, other.ID, cards.Items[0].ID)
	path := "/" + room.ID + "/messages"
	var page struct {
		Items []events.ChatMessageCreated
		Next  *string `json:"next_cursor"`
	}
	dmCall(t, s, b, http.MethodGet, path+"?limit=2", "", 200).decode(t, &page)
	require.Len(t, page.Items, 2)
	require.Equal(t, "乙", page.Items[0].Body)
	require.Equal(t, "丙", page.Items[1].Body)
	require.NotNil(t, page.Next)
	dmCall(t, s, b, http.MethodGet, path+"?limit=2&cursor="+url.QueryEscape(*page.Next), "", 200).decode(t, &page)
	require.Len(t, page.Items, 1)
	require.Equal(t, "甲", page.Items[0].Body)
	require.Nil(t, page.Next)
	mark := func(roomID, id string, want int) {
		t.Helper()
		dmCall(t, s, b, http.MethodPatch, "/"+roomID+"/read", fmt.Sprintf(`{"message_id":%q}`, id), want)
	}
	mark(other.ID, ids[1], 404)
	mark(room.ID, ids[1], 204)
	mark(room.ID, ids[0], 204)
	require.Equal(t, 1, dmList(t, s, b)[0].Unread)
	dmCall(t, s, a, http.MethodDelete, "/"+room.ID, "", 204)
	var before, after int
	count := "SELECT count(*) FROM platform.outbox_events WHERE type = 'direct.room_changed'"
	require.NoError(t, s.pool.QueryRow(t.Context(), count).Scan(&before))
	// 對方離開後仍可把留下的訊息標為已讀，只通知自己。
	mark(room.ID, ids[2], 204)
	require.Zero(t, dmList(t, s, b)[0].Unread)
	require.NoError(t, s.pool.QueryRow(t.Context(), count).Scan(&after))
	require.Equal(t, before+1, after)
	s.clk.Advance(7*24*time.Hour - time.Minute)
	dmCall(t, s, b, http.MethodGet, path, "", 200).decode(t, &page)
	require.Len(t, page.Items, 1)
	require.Equal(t, "丙", page.Items[0].Body)
	s.clk.Advance(time.Minute)
	dmCall(t, s, b, http.MethodGet, path, "", 200).decode(t, &page)
	require.Empty(t, page.Items)
	require.Zero(t, dmList(t, s, b)[0].Unread)
	for _, job := range s.container.Jobs() {
		if job.Name == "messaging.chat-retention" {
			require.NoError(t, job.Run(t.Context(), s.clk.Now()))
		}
	}
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT count(*) FROM messaging.chat_messages WHERE channel_type='DIRECT'").Scan(&n))
	require.Zero(t, n)
	dmCall(t, s, b, http.MethodPost, "", fmt.Sprintf(`{"character_id":%q}`, a.characterID), 409)
}

func TestDirectSendAndLeaveOrder(t *testing.T) {
	for _, first := range []string{"leave", "send"} {
		t.Run(first, func(t *testing.T) {
			s := newDMServer(t)
			a, b := s.member(t, "ORDERA", 80), s.member(t, "ORDERB", 80)
			room := dmOpen(t, s, a, b).ID
			channel := "direct:" + room
			ctx := t.Context()
			p, err := s.container.Identity.Resolve(ctx, b.token)
			require.NoError(t, err)
			observer := dialTestWS(t, s.srv, b.token)
			startGatewayAndOutbox(t, s.container, false)
			readWSUntil(t, observer, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
			require.Equal(t, "ack", subscribeRoom(t, observer, channel).Op)
			raw, err := json.Marshal(map[string]string{"room": channel, "client_msg_id": uuid.NewString(), "body": "競爭訊息"})
			require.NoError(t, err)
			send := func() error {
				_, err := s.container.Messaging.ClientOps()[0].Handle(ctx, p, raw)
				return err
			}
			sent, left := make(chan error, 1), make(chan result, 1)
			beginSend := func() { go func() { sent <- send() }() }
			beginLeave := func() {
				go func() {
					r, _ := s.send(t, http.MethodDelete, dmRooms+"/"+room, randomIP(), a.token, "")
					left <- r
				}()
			}
			// 第一筆等待房間鎖時仍持有帳號鎖，第二筆必須等到它提交。
			tx, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()
			var blocker int
			require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM messaging.direct_rooms WHERE id=$1 FOR UPDATE", room).Scan(&blocker))
			begin, next := beginLeave, beginSend
			if first == "send" {
				begin, next = beginSend, beginLeave
			}
			begin()
			waiting := s.waitForPartyQueryLock(t, blocker, "messaging.direct_rooms")
			next()
			s.waitForPartyQueryLock(t, waiting, "identity.accounts")
			require.NoError(t, tx.Commit(ctx))
			sendErr := waitForChatResult(t, sent)
			require.Equal(t, http.StatusNoContent, (<-left).status)
			require.ErrorIs(t, send(), messaging.ErrDirectClosed)
			history := s.lifecycleHistory(t, b, room)
			want := 0
			if first == "send" {
				require.NoError(t, sendErr)
				require.Len(t, history, 1)
				require.Equal(t, "競爭訊息", history[0].Body)
				want = 1
			} else {
				require.ErrorIs(t, sendErr, messaging.ErrDirectClosed)
				require.Empty(t, history)
			}
			// 同一個發布器的結束標記抵達前，逐一核對該房間實際收到的訊息。
			s.container.Publisher.PublishDirect(ctx, realtime.DirectEvent{
				ID: "999999", Room: channel, Type: events.TypeChatMessageCreated, TS: s.clk.Now(),
				Data: events.ChatMessageCreated{MessageID: "999999", Body: "結束", CreatedAt: s.clk.Now()},
			})
			seen := 0
			readWSUntil(t, observer, func(e realtime.WireEvent) bool {
				if e.Room != channel || e.Type != events.TypeChatMessageCreated {
					return false
				}
				if e.ID == "999999" {
					return true
				}
				seen++
				return false
			})
			require.Equal(t, want, seen)
		})
	}
}

func TestDirectPeerUpdatesAcrossSessions(t *testing.T) {
	s := newDMServer(t)
	a, b := s.member(t, "DMSYNCA", 60), s.member(t, "DMSYNCB", 65)
	device := s.member(t, "DMSYNCB", 65)
	// 第二台裝置只訂閱自己的帳號，不必開著聊天畫面。
	ws := dialTestWS(t, s.srv, device.token)
	startGatewayAndOutbox(t, s.container, true)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	room := dmOpen(t, s, a, b)
	check := func(unread int, left bool) {
		t.Helper()
		event := readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == "direct.room_changed" })
		require.JSONEq(t, fmt.Sprintf(`{"room_id":%q}`, room.ID), string(event.Data))
		cards := dmList(t, s, device)
		require.Len(t, cards, 1)
		require.Equal(t, room.ID, cards[0].ID)
		require.Equal(t, unread, cards[0].Unread)
		require.Equal(t, left, cards[0].Left)
	}
	check(0, false)
	s.sendLifecycleMessage(t, a, room.ID, "私訊內容")
	check(1, false)
	history := s.lifecycleHistory(t, b, room.ID)
	require.Len(t, history, 1)
	p, err := s.container.Identity.Resolve(t.Context(), a.token)
	require.NoError(t, err)
	senderEvents := func() int {
		t.Helper()
		var n int
		require.NoError(t, s.pool.QueryRow(t.Context(),
			"SELECT count(*) FROM platform.outbox_events WHERE type = 'direct.room_changed' AND room=$1",
			realtime.AccountRoom(p.AccountID)).Scan(&n))
		return n
	}
	before := senderEvents()
	dmCall(t, s, b, http.MethodPatch, "/"+room.ID+"/read", fmt.Sprintf(`{"message_id":%q}`, history[0].MessageID), 204)
	check(0, false)
	require.Equal(t, before, senderEvents())
	dmCall(t, s, a, http.MethodDelete, "/"+room.ID, "", 204)
	check(0, true)
	dmCall(t, s, b, http.MethodDelete, "/"+room.ID, "", 204)
	event := readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == "direct.room_changed" })
	require.JSONEq(t, fmt.Sprintf(`{"room_id":%q}`, room.ID), string(event.Data))
	require.Empty(t, dmList(t, s, device))
}

func TestDirectLeaveRevokesBothTabsOnlyForThatRoom(t *testing.T) {
	s := newDMServer(t)
	startGatewayAndOutbox(t, s.container, false)
	require.Eventually(t, func() bool {
		n, err := s.container.Redis.PubSubNumSub(t.Context(), realtime.EventsChannel).Result()
		return err == nil && n[realtime.EventsChannel] > 0
	}, 5*time.Second, 25*time.Millisecond)
	a, b, c := s.member(t, "TABA", 67), s.member(t, "TABB", 68), s.member(t, "TABC", 69)
	room := dmOpen(t, s, a, b)
	kept := dmOpen(t, s, a, c)
	first, second := dialTestWS(t, s.srv, a.token), dialTestWS(t, s.srv, a.token)
	peer := dialTestWS(t, s.srv, b.token)
	target := "direct:" + room.ID
	for _, w := range []*websocket.Conn{first, second} {
		require.Equal(t, "ack", subscribeRoom(t, w, target).Op)
		require.Equal(t, "ack", subscribeRoom(t, w, "direct:"+kept.ID).Op)
	}
	dmCall(t, s, a, http.MethodDelete, "/"+room.ID, "", 204)
	for _, w := range []*websocket.Conn{first, second} {
		revoked := readWSUntil(t, w, func(e realtime.WireEvent) bool { return e.Type == "subscription.revoked" })
		require.JSONEq(t, fmt.Sprintf(`{"room":%q}`, target), string(revoked.Data))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	send := func(w *websocket.Conn, room, body string) lobbyWSReply {
		t.Helper()
		return dmWSCall(t, ctx, w, map[string]string{
			"op": "chat.send", "ref": "send", "room": room, "client_msg_id": uuid.NewString(), "body": body,
		})
	}
	require.Equal(t, "MESSAGING_DIRECT_CLOSED", send(peer, target, "太晚了").Code)
	sender := dialTestWS(t, s.srv, c.token)
	require.Equal(t, "ack", send(sender, "direct:"+kept.ID, "其他對話").Op)
	for _, w := range []*websocket.Conn{first, second} {
		ev := readWSUntil(t, w, func(e realtime.WireEvent) bool { return e.Type == "chat.message_created" })
		require.Equal(t, "direct:"+kept.ID, ev.Room)
	}
}
