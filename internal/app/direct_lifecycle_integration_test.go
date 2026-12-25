//go:build integration

// 用途：從玩家兩端驗證身分變動後的私訊清單、固定角色及停止收送。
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

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func (s identityServer) sendLifecycleMessage(t *testing.T, actor partyActor, room, body string) {
	t.Helper()
	p, err := s.container.Identity.Resolve(t.Context(), actor.token)
	require.NoError(t, err)
	input, err := json.Marshal(map[string]string{"room": "direct:" + room, "client_msg_id": uuid.NewString(), "body": body})
	require.NoError(t, err)
	_, err = s.container.Messaging.ClientOps()[0].Handle(t.Context(), p, input)
	require.NoError(t, err)
}

func (s identityServer) lifecycleHistory(t *testing.T, actor partyActor, id string) []events.ChatMessageCreated {
	t.Helper()
	var page struct{ Items []events.ChatMessageCreated }
	dmCall(t, s, actor, http.MethodGet, "/"+id+"/messages", "", 200).decode(t, &page)
	return page.Items
}

func (s identityServer) requireLifecycleRoom(t *testing.T, actor partyActor, id string, peerID uuid.UUID, left bool) {
	t.Helper()
	rooms := dmList(t, s, actor)
	require.Len(t, rooms, 1)
	require.Equal(t, id, rooms[0].ID)
	require.Equal(t, peerID, rooms[0].Peer.ID)
	require.Equal(t, left, rooms[0].Left)
}

func (s identityServer) requireDirectClosed(t *testing.T, actor, peer partyActor) {
	t.Helper()
	r := dmCall(t, s, actor, http.MethodPost, "",
		fmt.Sprintf(`{"character_id":%q}`, peer.characterID), http.StatusConflict)
	require.Equal(t, "MESSAGING_DIRECT_CLOSED", problem(t, r).Code)
}

func TestDirectLifecycle_GuestEndAndRegistration(t *testing.T) {
	for _, action := range []string{"登出", "到期", "登入既有會員", "原地註冊"} {
		t.Run(action, func(t *testing.T) {
			s := newDMServer(t)
			peer := s.member(t, "KEEPPEER", 90)
			guest := s.guestActor(t)
			id := dmOpen(t, s, guest, peer).ID
			s.requireLifecycleRoom(t, peer, id, guest.characterID, false)
			switch action {
			case "登出":
				s.logoutBeforeGuest(t, guest)
				require.Empty(t, dmList(t, s, s.guestActor(t)))
			case "到期":
				s.clk.Advance(30 * time.Minute)
				n, err := s.container.Identity.ExpireInactiveGuests(t.Context())
				require.NoError(t, err)
				require.Equal(t, 1, n)
			case "登入既有會員":
				current := s.quickLoginMember(t, "EXISTING", 52)
				r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token,
					`{"intent":"login","account_name":"EXISTING","pin":"1234"}`)
				require.Equal(t, http.StatusOK, r.status, string(r.body))
				require.NotEmpty(t, cookies)
				current.token = cookies[0].Value
				require.Empty(t, dmList(t, s, current))
			case "原地註冊":
				r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token,
					`{"intent":"register","player_code":"TEST0025","account_name":"DMREG","pin":"1234","name":"保留對話","job_class_id":100,"level":55}`)
				require.Equal(t, http.StatusOK, r.status, string(r.body))
				require.NotEmpty(t, cookies)
				guest.token = cookies[0].Value
				s.requireLifecycleRoom(t, guest, id, peer.characterID, false)
			}
			s.requireLifecycleRoom(t, peer, id, guest.characterID, action != "原地註冊")
		})
	}
}

func TestDirectLifecycle_GuestPurgeWaitsForEitherSendersHistory(t *testing.T) {
	for _, sender := range []string{"訪客", "對方"} {
		t.Run(sender, func(t *testing.T) {
			s := newDMServer(t)
			peer, guest := s.member(t, "DMPURGE", 90), s.guestActor(t)
			id := dmOpen(t, s, guest, peer).ID
			actor := guest
			if sender == "對方" {
				actor = peer
			}
			s.sendLifecycleMessage(t, actor, id, "留言")
			s.logoutBeforeGuest(t, guest)
			s.clk.Advance(7*24*time.Hour - time.Microsecond)
			n, err := s.container.Identity.PurgeExpiredGuests(t.Context())
			require.NoError(t, err)
			require.Zero(t, n)
			s.requireLifecycleRoom(t, peer, id, guest.characterID, true)
			messages := s.lifecycleHistory(t, peer, id)
			require.Len(t, messages, 1)
			require.Equal(t, actor.characterID, messages[0].Sender.ID)
			s.clk.Advance(time.Microsecond)
			require.Empty(t, s.lifecycleHistory(t, peer, id))
			n, err = s.container.Identity.PurgeExpiredGuests(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, n)
			require.Empty(t, s.lifecycleHistory(t, peer, id))
			var page struct{ Items []map[string]any }
			dmCall(t, s, peer, http.MethodGet, "", "", 200).decode(t, &page)
			require.Len(t, page.Items, 1)
			require.Equal(t, id, page.Items[0]["id"])
			require.Equal(t, true, page.Items[0]["peer_left"])
			require.Contains(t, page.Items[0], "peer")
			require.Nil(t, page.Items[0]["peer"])
			dmCall(t, s, peer, http.MethodDelete, "/"+id, "", 204)
			require.Empty(t, dmList(t, s, peer))
		})
	}
}

func TestDirectLifecycle_LeavingOnlyAfterLastCharacter(t *testing.T) {
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			s := newDMServer(t)
			a, b := s.member(t, "DMOWNER", 60), s.member(t, "DMPEER", 82)
			id := dmOpen(t, s, a, b).ID
			second := s.createSecondCharacter(t, a, "第二角色", 50)
			s.membershipRequest(t, a, http.MethodPatch, "/me/session",
				fmt.Sprintf(`{"current_character_id":%q}`, second), http.StatusOK)
			disable := func(characterID uuid.UUID) {
				t.Helper()
				path := "/me/characters/" + characterID.String()
				if method == http.MethodDelete {
					s.membershipRequest(t, a, method, path, "", http.StatusNoContent)
				} else {
					s.membershipRequest(t, a, method, path, `{"is_active":false}`, http.StatusOK)
				}
			}
			disable(a.characterID)
			s.requireLifecycleRoom(t, a, id, b.characterID, false)
			s.requireLifecycleRoom(t, b, id, a.characterID, false)
			s.sendLifecycleMessage(t, a, id, "沿用原角色")
			s.sendLifecycleMessage(t, b, id, "回覆")
			history := s.lifecycleHistory(t, b, id)
			require.Len(t, history, 2)
			senders := make(map[string]uuid.UUID)
			for _, message := range history {
				senders[message.Body] = message.Sender.ID
			}
			require.Equal(t, map[string]uuid.UUID{"沿用原角色": a.characterID, "回覆": b.characterID}, senders)
			disable(second)
			s.requireLifecycleRoom(t, b, id, a.characterID, true)
			if method == http.MethodDelete {
				resp := s.membershipRequest(t, a, http.MethodPatch, "/me/characters/"+second.String(), `{"is_active":true,"player_code":"DIRECT02"}`, http.StatusNotFound)
				require.Equal(t, identity.ErrCharacterNotFound.Code, problem(t, resp).Code)
				s.createSecondCharacter(t, a, "新角色", 50)
			} else {
				s.membershipRequest(t, a, http.MethodPatch, "/me/characters/"+second.String(), `{"is_active":true}`, http.StatusOK)
				s.membershipRequest(t, a, http.MethodPatch, "/me/session",
					fmt.Sprintf(`{"current_character_id":%q}`, second), http.StatusOK)
			}
			require.Empty(t, dmList(t, s, a))
			s.requireDirectClosed(t, a, b)
		})
	}
}

func TestDirectLifecycle_SendAfterAnotherDeviceDeactivatesCurrentCharacter(t *testing.T) {
	s := newDMServer(t)
	first := s.quickLoginMember(t, "DMDUAL", 82)
	peer := s.member(t, "DMFRIEND", 75)
	id := dmOpen(t, s, first, peer).ID
	alt := s.createSecondCharacter(t, first, "第二角色", 53)
	login, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"intent":"login","account_name":"DMDUAL","pin":"1234"}`)
	require.Equal(t, http.StatusOK, login.status, string(login.body))
	require.NotEmpty(t, cookies)
	second := partyActor{token: cookies[0].Value, characterID: alt}
	require.NotEqual(t, first.token, second.token)
	s.membershipRequest(t, second, http.MethodPatch, "/me/session",
		fmt.Sprintf(`{"current_character_id":%q}`, alt), http.StatusOK)
	s.membershipRequest(t, second, http.MethodDelete, "/me/characters/"+first.characterID.String(), "", http.StatusNoContent)
	p, err := s.container.Identity.Resolve(t.Context(), first.token)
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, p.CharacterID)
	s.requireLifecycleRoom(t, first, id, peer.characterID, false)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws := dialTestWS(t, s.srv, first.token)
	msg := map[string]string{"op": "chat.send", "ref": "send", "room": "direct:" + id, "client_msg_id": uuid.NewString(), "body": "先前的對話"}
	ack := dmWSCall(t, ctx, ws, msg)
	require.Equal(t, "ack", ack.Op, ack.Code)
	msg["ref"] = "retry"
	replay := dmWSCall(t, ctx, ws, msg)
	require.Equal(t, "ack", replay.Op, replay.Code)
	require.JSONEq(t, string(ack.Data), string(replay.Data))
	history := s.lifecycleHistory(t, peer, id)
	require.Len(t, history, 1)
	require.Equal(t, first.characterID, history[0].Sender.ID)
	require.Equal(t, msg["body"], history[0].Body)
	require.Equal(t, history, s.lifecycleHistory(t, second, id))
}

func TestDirectLifecycle_DeactivationAllowsAccountKeyShare(t *testing.T) {
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			s := newDMServer(t)
			a, peer := s.member(t, "DMLOCK", 60), s.member(t, "DMPAIR", 82)
			id := dmOpen(t, s, a, peer).ID
			p, err := s.container.Identity.Resolve(t.Context(), a.token)
			require.NoError(t, err)
			tx, err := s.pool.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()
			// 另一筆交易正在檢查帳號外鍵，停用角色不會修改被參照的鍵。
			var locked uuid.UUID
			require.NoError(t, tx.QueryRow(t.Context(), `SELECT id FROM identity.accounts
				WHERE id=$1 FOR KEY SHARE`, p.AccountID).Scan(&locked))
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			if method == http.MethodDelete {
				err = s.container.Identity.DeleteCharacter(ctx, p, a.characterID)
			} else {
				_, err = s.container.Identity.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
					CharacterID: a.characterID, IsActive: opt.Of(false),
				})
			}
			require.NoError(t, err)
			require.NoError(t, tx.Commit(t.Context()))
			s.requireLifecycleRoom(t, peer, id, a.characterID, true)
		})
	}
}

func TestDirectLifecycle_DeactivationRevokesAllRooms(t *testing.T) {
	s := newDMServer(t)
	owner := s.member(t, "DMOWNER", 82)
	peers := []partyActor{s.member(t, "DMB", 55), s.member(t, "DMC", 70), s.member(t, "DMD", 80)}
	ids := make([]string, len(peers))
	var expected []string
	for i, peer := range peers {
		ids[i] = dmOpen(t, s, owner, peer).ID
		expected = append(expected, "direct:"+ids[i])
		s.sendLifecycleMessage(t, owner, ids[i], "原始訊息")
	}
	s.membershipRequest(t, owner, http.MethodDelete, "/me/characters/"+owner.characterID.String(), "", 204)
	require.Empty(t, dmList(t, s, owner))
	for i, peer := range peers {
		s.requireLifecycleRoom(t, peer, ids[i], owner.characterID, true)
		history := s.lifecycleHistory(t, peer, ids[i])
		require.Len(t, history, 1)
		require.Equal(t, "原始訊息", history[0].Body)
		ws := dialTestWS(t, s.srv, peer.token)
		require.Equal(t, "MESSAGING_DIRECT_CLOSED", sendChat(t, ws, expected[i], uuid.NewString(), "已停用").Code)
	}
	// xmin 對應停用角色的交易，cmin 可區分該交易中不同批次的 INSERT。
	var revoked []string
	var batches int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT array_agg(e.data->>'room'), count(DISTINCT e.cmin::text)
		FROM platform.outbox_events e JOIN identity.characters c ON c.xmin=e.xmin
		WHERE c.id=$1 AND e.room='account:'||c.account_id::text AND e.type='subscription.revoked'`,
		owner.characterID).Scan(&revoked, &batches))
	require.ElementsMatch(t, expected, revoked)
	require.Equal(t, 1, batches)
}

func TestDirectLifecycle_LeaveFailureRollsBackIdentity(t *testing.T) {
	s := newDMServer(t)
	peer, guest := s.member(t, "DMRETRY", 82), s.guestActor(t)
	id := dmOpen(t, s, guest, peer).ID
	_, err := s.pool.Exec(t.Context(), `ALTER TABLE messaging.direct_rooms
		ADD CONSTRAINT test_keep_room CHECK (NOT low_left AND NOT high_left)`)
	require.NoError(t, err)
	s.membershipRequest(t, peer, http.MethodDelete, "/me/characters/"+peer.characterID.String(), "", 500)
	s.membershipRequest(t, guest, http.MethodPost, "/auth/logout", "", 500)
	require.Equal(t, id, dmOpen(t, s, peer, guest).ID)
	require.Equal(t, id, dmOpen(t, s, guest, peer).ID)
	_, err = s.pool.Exec(t.Context(), `ALTER TABLE messaging.direct_rooms DROP CONSTRAINT test_keep_room`)
	require.NoError(t, err)
	s.logoutBeforeGuest(t, guest)
	s.requireLifecycleRoom(t, peer, id, guest.characterID, true)
}
