//go:build integration

// 用途：驗證隊伍聊天的限流、跨實例晚到的訊息、送出與成員異動的交易順序。
package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPartyChatRateAndActivity(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.guestActor(t)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	ctx := t.Context()
	original := s.clk.Now()
	s.clk.Advance(time.Minute)
	ws := dialTestWS(t, s.srv, leader.token)
	room := realtime.PartyChatRoom(party.ID)
	send := func(room, body string) lobbyWSReply {
		t.Helper()
		return sendChat(t, ws, room, uuid.NewString(), body)
	}
	require.Equal(t, "ack", send(realtime.RoomLobby, "在大廳").Op)
	blank := send(room, "  \t\u3000")
	require.Equal(t, "ack", blank.Op)
	require.Empty(t, blank.Data)
	for i := range 5 {
		require.Equal(t, "ack", send(room, fmt.Sprint(i)).Op)
	}
	throttled := send(room, "稍後再試")
	require.Equal(t, "REQUEST_RATE_LIMITED", throttled.Code)
	require.Equal(t, 1, throttled.RetryAfter)
	s.clk.Advance(time.Second)
	require.Equal(t, "ack", send(room, "可以繼續了").Op)
	var count int
	var last, activity time.Time
	var revision int64
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*), max(created_at) FROM messaging.party_chat_activity_v WHERE party_id=$1`, party.ID).Scan(&count, &last))
	require.Equal(t, 6, count)
	require.True(t, last.Equal(s.clk.Now()))
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT revision,last_activity_at FROM party.parties WHERE id=$1`, party.ID).Scan(&revision, &activity))
	require.Equal(t, party.Revision, revision)
	require.True(t, activity.Equal(original))
	var durable int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events WHERE type='chat.message_created'`).Scan(&durable))
	require.Zero(t, durable)
	s.clk.Advance(time.Second)
	require.Equal(t, "MESSAGING_CHAT_MESSAGE_TOO_LONG", send(room, strings.Repeat("字", 2001)).Code)
}

func TestPartyChat_SharedAccountRateLimit(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.quickLoginMember(t, "TWOCHATS", 80)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	login, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"intent":"login","account_name":"TWOCHATS","pin":"1234"}`)
	require.Equal(t, http.StatusOK, login.status)
	require.NotEmpty(t, cookies)
	require.NotEqual(t, leader.token, cookies[0].Value)
	first := dialTestWS(t, s.srv, leader.token)
	second := dialTestWS(t, s.srv, cookies[0].Value)
	room := realtime.PartyChatRoom(party.ID)
	for i := range 5 {
		ws := first
		if i%2 == 1 {
			ws = second
		}
		require.Equal(t, "ack", sendChat(t, ws, room, uuid.NewString(), fmt.Sprint(i)).Op)
	}
	limited := sendChat(t, second, room, uuid.NewString(), "第六則")
	require.Equal(t, "REQUEST_RATE_LIMITED", limited.Code)
	require.Equal(t, 1, limited.RetryAfter)
	s.clk.Advance(time.Second)
	require.Equal(t, "ack", sendChat(t, second, room, uuid.NewString(), "一秒後").Op)
	require.Equal(t, "REQUEST_RATE_LIMITED", sendChat(t, first, room, uuid.NewString(), "另一條連線").Code)
	require.Len(t, s.partyMessages(t, leader, party.ID), 6)
}

func TestPartyChatLateDeliveryAfterAdmission(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SAYFIRST", 80)
	player := s.member(t, "SAYLATER", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	room := realtime.PartyChatRoom(party.ID)
	insert := func(body string) realtime.DirectEvent {
		t.Helper()
		var id string
		require.NoError(t, s.pool.QueryRow(ctx, `INSERT INTO messaging.chat_messages
			(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
			VALUES ('PARTY',$1,$2,gen_random_uuid(),$3,$4) RETURNING id::text`, party.ID, leader.characterID, body, s.clk.Now()).Scan(&id))
		return realtime.DirectEvent{
			ID: id, Room: room, Type: events.TypeChatMessageCreated, TS: s.clk.Now(),
			Data: events.ChatMessageCreated{MessageID: id, Body: body, CreatedAt: s.clk.Now()},
		}
	}
	before := insert("入隊前")
	a, _ := s.apply(t, player, party.ID, "", 201)
	require.Equal(t, "ACCEPTED", a.Status)
	ws := dialTestWS(t, s.srv, player.token)
	sub := subscribeRoom(t, ws, realtime.RoomPartiesPublic)
	require.Equal(t, "ack", sub.Op, sub.Code)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	sub = subscribeRoom(t, ws, room)
	require.Equal(t, "ack", sub.Op, sub.Code)
	after := insert("已入隊")
	// 模擬另一個 API 實例稍晚才發布入隊前已提交的訊息。
	s.container.Publisher.PublishDirect(ctx, before, after)
	ev := readWSUntil(t, ws, func(ev realtime.WireEvent) bool { return ev.Room == room })
	require.Equal(t, after.ID, ev.ID)
}

func (s identityServer) waitForPartyQueryLock(t *testing.T, blocker int, table string) int {
	t.Helper()
	var pid int
	require.Eventually(t, func() bool {
		err := s.pool.QueryRow(t.Context(), `SELECT pid FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock'
			  AND $1::int=ANY(pg_blocking_pids(pid)) AND query LIKE $2
		`, blocker, "%"+table+"%").Scan(&pid)
		return err == nil
	}, 3*time.Second, 20*time.Millisecond)
	return pid
}

func TestPartyChatWaitForInFlightMessage(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "MSGHOST", 80)
	player := s.member(t, "MSGJOIN", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	// 模擬發言已通過資格檢查，但訊息還沒有提交。
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.party_members
		WHERE party_id=$1 AND character_id=$2 FOR SHARE`, party.ID, leader.characterID).Scan(&blocker))
	_, err = tx.Exec(ctx, `INSERT INTO messaging.chat_messages
		(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
		VALUES ('PARTY',$1,$2,gen_random_uuid(),'入隊前的訊息',$3)`, party.ID, leader.characterID, s.clk.Now())
	require.NoError(t, err)
	finished := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, "/parties/"+party.ID.String()+"/applications", randomIP(), player.token,
			fmt.Sprintf(`{"character_id":%q}`, player.characterID))
		finished <- r
	}()
	s.waitForPartyQueryLock(t, blocker, "party.party_members")
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-finished:
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
	case <-time.After(6 * time.Second):
		t.Fatal("等待入隊逾時")
	}
	require.Empty(t, s.partyMessages(t, player, party.ID))
	require.Len(t, s.partyMessages(t, leader, party.ID), 1)
}

func TestPartyChatJoinWaitsForInFlightVisitorMessage(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "MSGVHOST", 80)
	visitor := s.member(t, "MSGVSEE", 60)
	player := s.member(t, "MSGVJOIN", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	s.enterQuick(t, visitor, party.ID, "", http.StatusNoContent)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	// 模擬看房者發言已通過資格檢查，但訊息還沒有提交。
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.party_visitors
		WHERE party_id=$1 AND character_id=$2 FOR SHARE`, party.ID, visitor.characterID).Scan(&blocker))
	_, err = tx.Exec(ctx, `INSERT INTO messaging.chat_messages
		(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
		VALUES ('PARTY',$1,$2,gen_random_uuid(),'入隊前的看房發言',$3)`, party.ID, visitor.characterID, s.clk.Now())
	require.NoError(t, err)
	finished := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, "/parties/"+party.ID.String()+"/applications", randomIP(), player.token,
			fmt.Sprintf(`{"character_id":%q}`, player.characterID))
		finished <- r
	}()
	s.waitForPartyQueryLock(t, blocker, "party.party_visitors")
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-finished:
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
	case <-time.After(6 * time.Second):
		t.Fatal("等待入隊逾時")
	}
	require.Empty(t, s.partyMessages(t, player, party.ID))
	require.Len(t, s.partyMessages(t, leader, party.ID), 1)
}

func (s identityServer) sendPartyChatAsync(t *testing.T, p principal.Principal, partyID uuid.UUID, body string) <-chan error {
	t.Helper()
	ctx := t.Context()
	raw, err := json.Marshal(map[string]string{"room": realtime.PartyChatRoom(partyID), "client_msg_id": uuid.NewString(), "body": body})
	require.NoError(t, err)
	finished := make(chan error, 1)
	go func() {
		_, err := s.container.Messaging.ClientOps()[0].Handle(ctx, p, raw)
		finished <- err
	}()
	return finished
}

func waitForChatResult(t *testing.T, finished <-chan error) error {
	t.Helper()
	select {
	case err := <-finished:
		return err
	case <-time.After(6 * time.Second):
		t.Fatal("等待發言逾時")
		return nil
	}
}

func TestPartyChat_SessionExpiresWhileWaitingForAccount(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SAYEXP", 80)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, leader.token)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `UPDATE identity.sessions SET expires_at=$1 WHERE id=$2`, s.clk.Now().Add(time.Second), p.SessionID)
	require.NoError(t, err)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM identity.accounts WHERE id=$1 FOR SHARE`, p.AccountID).Scan(&blocker))
	finished := s.sendPartyChatAsync(t, p, party.ID, "已到期")
	s.waitForPartyQueryLock(t, blocker, "identity.accounts")
	s.clk.Advance(time.Second)
	require.NoError(t, tx.Commit(ctx))
	testkit.RequireCode(t, waitForChatResult(t, finished), "ACCESS_SESSION_REQUIRED")
	var count int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, party.ID).Scan(&count))
	require.Zero(t, count)
}

func TestPartyChat_LeaderWaitingForAdmissionAllowsNotification(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SAYNOTE", 80)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, leader.token)
	require.NoError(t, err)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()

	// 模擬入隊已鎖住現有成員，隊長才開始發言。
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.parties WHERE id=$1 FOR UPDATE`, party.ID).Scan(&blocker))
	_, err = tx.Exec(ctx, `SELECT id FROM party.party_members WHERE party_id=$1 AND character_id=$2 FOR UPDATE`, party.ID, leader.characterID)
	require.NoError(t, err)
	finished := s.sendPartyChatAsync(t, p, party.ID, "歡迎入隊")
	s.waitForPartyQueryLock(t, blocker, "party.party_members")

	// 入隊通知的外鍵檢查須能取得隊長帳號的 KEY SHARE，否則會與等待成員列的發言互鎖。
	_, err = tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO messaging.notifications (id,account_id,type,data,created_at)
		VALUES (gen_random_uuid(),$1,'party.member_joined','{}',$2)`, p.AccountID, s.clk.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, waitForChatResult(t, finished))
	messages := s.partyMessages(t, leader, party.ID)
	require.Len(t, messages, 1)
	require.Equal(t, "歡迎入隊", messages[0].Body)
}

func TestPartyChatRecheckAfterRemoval(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SAYLDR", 80)
	player := s.member(t, "SAYWAIT", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	s.apply(t, player, party.ID, "", 201)
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, player.token)
	require.NoError(t, err)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.parties WHERE id=$1 FOR UPDATE`, party.ID).Scan(&blocker))
	_, err = tx.Exec(ctx, `UPDATE party.party_members SET left_at=$3,leave_reason='KICKED' WHERE party_id=$1 AND character_id=$2`, party.ID, player.characterID, s.clk.Now())
	require.NoError(t, err)
	finished := s.sendPartyChatAsync(t, p, party.ID, "不應送出")
	s.waitForPartyQueryLock(t, blocker, "party.party_members")
	require.NoError(t, tx.Commit(ctx))
	testkit.RequireCode(t, waitForChatResult(t, finished), "ACCESS_FORBIDDEN")
	var count int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, party.ID).Scan(&count))
	require.Zero(t, count)
}

func TestPartyChatRetention(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SAYTIME", 80)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	now := s.clk.Now()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO messaging.chat_messages(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
		SELECT 'PARTY',$1,$2,gen_random_uuid(),i::text,$3::timestamptz - interval '24 hours' FROM generate_series(1,501) i`, party.ID, leader.characterID, now)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `INSERT INTO messaging.chat_messages(channel_type,channel_id,sender_character_id,client_msg_id,body,body_html,body_html_sha256,created_at)
		VALUES ('PARTY',$1,$2,gen_random_uuid(),'保留',NULL,NULL,$3),
		       ('GUILD',$1,$2,gen_random_uuid(),NULL,'公會',sha256(convert_to('公會','UTF8')),$3::timestamptz - interval '2 days')`, party.ID, leader.characterID, now)
	require.NoError(t, err)
	for _, job := range s.container.Jobs() {
		if job.Name == "messaging.chat-retention" {
			require.NoError(t, job.Run(t.Context(), now))
		}
	}
	var total int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, party.ID).Scan(&total))
	require.Equal(t, 2, total)
	history := s.partyMessages(t, leader, party.ID)
	require.Len(t, history, 1)
	require.Equal(t, "保留", history[0].Body)
}
