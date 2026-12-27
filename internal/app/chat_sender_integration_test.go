//go:build integration

// 用途：驗證發言時附上的角色與實際發言角色不一致就拒絕，不會用玩家沒看到的角色發言。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	senderMismatch   = "MESSAGING_CHAT_SENDER_MISMATCH"
	clientIDConflict = "MESSAGING_CHAT_CLIENT_ID_CONFLICT"
)

// chatAs 直接呼叫發言操作並附上畫面顯示的角色，不經過連線的發言頻率限制。fields 可以覆寫預設欄位。
func (s identityServer) chatAs(ctx context.Context, p principal.Principal, room, key string, shown uuid.UUID, fields map[string]any) (json.RawMessage, error) {
	request := map[string]any{"room": room, "client_msg_id": key, "sender_character_id": shown}
	if strings.HasPrefix(room, "guild:") {
		request["body_html"] = "<p>集合</p>"
	} else {
		request["body"] = "集合"
	}
	maps.Copy(request, fields)
	raw, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return s.container.Messaging.ClientOps()[0].Handle(ctx, p, raw)
}

func (s identityServer) switchCharacter(t *testing.T, actor partyActor, characterID uuid.UUID) principal.Principal {
	t.Helper()
	s.membershipRequest(t, actor, http.MethodPatch, "/me/session", fmt.Sprintf(`{"current_character_id":%q}`, characterID), http.StatusOK)
	return s.mentionPrincipal(t, actor)
}

func (s identityServer) requireChatSenders(t *testing.T, want map[string]uuid.UUID) {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), "SELECT client_msg_id::text, sender_character_id FROM messaging.chat_messages")
	require.NoError(t, err)
	defer rows.Close()
	got := map[string]uuid.UUID{}
	for rows.Next() {
		var key string
		var sender uuid.UUID
		require.NoError(t, rows.Scan(&key, &sender))
		got[key] = sender
	}
	require.NoError(t, rows.Err())
	require.Equal(t, want, got)
}

func TestChatSender_ChecksCharacterInEveryRoom(t *testing.T) {
	s := newIdentityServer(t)
	player, stranger := s.member(t, "SNPLAY", 80), s.member(t, "SNOTHER", 60)
	alt := s.leaveAlt(t, player)
	party, _ := s.createParty(t, player, createBody(player.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), http.StatusCreated)
	application, _ := s.apply(t, alt, party.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", application.Status)
	guild := s.membershipGuild(t, player, `{"name":"發言公會","join_mode":"OPEN"}`)
	stored := map[string]uuid.UUID{}

	for _, room := range []string{"lobby", realtime.PartyChatRoom(party.ID), "guild:" + strings.TrimPrefix(guild, "/guilds/")} {
		t.Run(room[:5], func(t *testing.T) {
			p := s.switchCharacter(t, player, player.characterID)
			delivered := uuid.NewString()
			first, err := s.chatAs(t.Context(), p, room, delivered, player.characterID, nil)
			require.NoError(t, err)
			require.NotEmpty(t, first)
			stored[delivered] = player.characterID
			again, err := s.chatAs(t.Context(), p, room, delivered, player.characterID, nil)
			require.NoError(t, err)
			require.JSONEq(t, string(first), string(again))

			p = s.switchCharacter(t, player, alt.characterID)
			pending := uuid.NewString()
			for name, shown := range map[string]uuid.UUID{
				"切換前的角色": player.characterID, "別人的角色": stranger.characterID, "不存在的角色": uuid.New(), "角色編號為零": uuid.Nil,
			} {
				ack, err := s.chatAs(t.Context(), p, room, pending, shown, nil)
				testkit.RequireCode(t, err, senderMismatch)
				require.Empty(t, ack, name)
			}
			// 訊息先前已送達時要回識別碼衝突，前端才不會讓玩家重複發言。
			_, err = s.chatAs(t.Context(), p, room, delivered, player.characterID, nil)
			testkit.RequireCode(t, err, clientIDConflict)
			s.requireChatSenders(t, stored)

			_, err = s.chatAs(t.Context(), p, room, pending, alt.characterID, nil)
			require.NoError(t, err)
			stored[pending] = alt.characterID
			_, err = s.chatAs(t.Context(), p, room, pending, player.characterID, nil)
			testkit.RequireCode(t, err, clientIDConflict)
			s.requireChatSenders(t, stored)
		})
	}
}

func TestChatSender_RejectedMessageHasNoEffect(t *testing.T) {
	s := newIdentityServer(t)
	player, target := s.member(t, "SNTAB", 80), s.member(t, "SNTAG", 60)
	alt := s.leaveAlt(t, player)
	s.speak(t, target, "lobby", "徵一位")
	reader := dialTestWS(t, s.srv, "")
	startGatewayAndOutbox(t, s.container, true)
	readWSUntil(t, reader, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	require.Equal(t, "ack", subscribeRoom(t, reader, "lobby").Op)
	s.switchCharacter(t, player, alt.characterID)

	sender := dialTestWS(t, s.srv, player.token)
	send := func(key string, shown uuid.UUID) lobbyWSReply {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return lobbyWSCall(t, ctx, sender, map[string]string{
			"op": "chat.send", "ref": "sender", "room": "lobby", "client_msg_id": key, "body": mentionBody,
			"mention_character_id": target.characterID.String(), "sender_character_id": shown.String(),
		})
	}
	reply := send(uuid.NewString(), player.characterID)
	require.Equal(t, "error", reply.Op)
	require.Equal(t, senderMismatch, reply.Code)
	require.Empty(t, reply.Data)
	require.Zero(t, reply.RetryAfter)
	require.Empty(t, s.notificationTypes(t, target))
	s.requireGuildCount(t, 1, "SELECT count(*) FROM messaging.chat_messages")

	s.clk.Advance(lobbyChatWait)
	accepted := send(uuid.NewString(), alt.characterID)
	require.Equal(t, "ack", accepted.Op, accepted.Code)
	var ack mentionedMessage
	require.NoError(t, json.Unmarshal(accepted.Data, &ack))
	event := readWSUntil(t, reader, func(e realtime.WireEvent) bool { return e.Type == "chat.message_created" })
	require.Equal(t, ack.MessageID, event.ID, "被拒絕的訊息不能廣播")
	require.Equal(t, []string{mentionType}, s.notificationTypes(t, target))
}

func TestChatSender_KeepsExistingErrors(t *testing.T) {
	s := newIdentityServer(t)
	host, outsider := s.member(t, "SNHOST", 80), s.member(t, "SNOUT", 60)
	party, _ := s.createParty(t, host, createBody(host.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	guild := s.membershipGuild(t, host, `{"name":"拒絕公會","join_mode":"OPEN"}`)
	visitor := s.mentionPrincipal(t, outsider)
	unselected := visitor
	unselected.CharacterID = uuid.Nil
	guest := s.guestActor(t)
	ended := s.mentionPrincipal(t, guest)
	s.logoutBeforeGuest(t, guest)

	for _, tc := range []struct {
		name   string
		p      principal.Principal
		room   string
		fields map[string]any
		code   string
	}{
		{"沒有登入", principal.Principal{}, "lobby", nil, apperr.ErrSessionRequired.Code},
		{"身分已結束", ended, "lobby", nil, apperr.ErrSessionRequired.Code},
		{"沒有目前角色", unselected, "lobby", nil, "IDENTITY_CURRENT_CHARACTER_REQUIRED"},
		{"不在隊伍", visitor, realtime.PartyChatRoom(party.ID), nil, apperr.ErrForbidden.Code},
		{"不在公會", visitor, "guild:" + strings.TrimPrefix(guild, "/guilds/"), nil, apperr.ErrForbidden.Code},
		{"訊息過長", visitor, "lobby", map[string]any{"body": strings.Repeat("字", 2001)}, "MESSAGING_CHAT_MESSAGE_TOO_LONG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.chatAs(t.Context(), tc.p, tc.room, uuid.NewString(), uuid.New(), tc.fields)
			testkit.RequireCode(t, err, tc.code)
		})
	}
	ack, err := s.chatAs(t.Context(), visitor, "lobby", uuid.NewString(), uuid.New(), map[string]any{"body": " \t "})
	require.NoError(t, err)
	require.Empty(t, ack)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.chat_messages")
}

func TestChatSender_RetryWaitsForDeliveredMessage(t *testing.T) {
	s := newIdentityServer(t)
	player := s.member(t, "SNWAIT", 80)
	alt := s.leaveAlt(t, player)
	before := s.mentionPrincipal(t, player)
	after := before
	after.CharacterID = alt.characterID
	tx, err := s.pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(t.Context(),
		"SELECT pg_backend_pid() FROM identity.accounts WHERE id=$1 FOR UPDATE", s.membershipAccount(t, player)).Scan(&blocker))

	key := uuid.NewString()
	send := func(p principal.Principal) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := s.chatAs(t.Context(), p, "lobby", key, player.characterID, nil)
			done <- err
		}()
		return done
	}
	delivered := send(before)
	waiting := s.waitForPartyQueryLock(t, blocker, "identity.accounts")
	retried := send(after)
	s.waitForPartyQueryLock(t, waiting, "identity.accounts")
	require.NoError(t, tx.Rollback(t.Context()))
	for name, result := range map[string]<-chan error{"": delivered, clientIDConflict: retried} {
		select {
		case err := <-result:
			if name == "" {
				require.NoError(t, err)
			} else {
				testkit.RequireCode(t, err, name)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("等待發言逾時")
		}
	}
	s.requireChatSenders(t, map[string]uuid.UUID{key: player.characterID})
}

func TestChatSender_ConcurrentSwitchNeverChangesSender(t *testing.T) {
	s := newIdentityServer(t)
	player := s.member(t, "SNRACE", 80)
	alt := s.leaveAlt(t, player)
	p := s.mentionPrincipal(t, player)
	// 一條持續切換角色直到發言全部結束，其他同時以原本的角色發言。
	var speaking atomic.Int32
	speaking.Store(3)
	for _, err := range testkit.RunConcurrently(4, func(i int) error {
		if i == 0 {
			for round := 0; speaking.Load() > 0; round++ {
				next := []uuid.UUID{alt.characterID, player.characterID}[round%2]
				if _, err := s.container.Identity.SwitchSessionCharacter(t.Context(), p, next); err != nil {
					return err
				}
			}
			return nil
		}
		defer speaking.Add(-1)
		for range 12 {
			current, err := s.container.Identity.Resolve(t.Context(), player.token)
			if err != nil {
				return err
			}
			_, err = s.chatAs(t.Context(), current, "lobby", uuid.NewString(), player.characterID, nil)
			if err != nil && apperr.CodeOf(err) != senderMismatch {
				return err
			}
		}
		return nil
	}) {
		require.NoError(t, err)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.chat_messages WHERE sender_character_id<>$1", player.characterID)
}
