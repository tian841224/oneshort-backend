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
	"github.com/jackc/pgx/v5"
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
				s.clk.Advance(24 * time.Hour)
				n, err := s.container.Identity.ExpireInactiveGuests(t.Context())
				require.NoError(t, err)
				require.Equal(t, 1, n)
			case "登入既有會員":
				current := s.quickLoginMember(t, "EXISTING", 52)
				r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token,
					`{"code":"EXISTING","pin":"1234"}`)
				require.Equal(t, http.StatusOK, r.status, string(r.body))
				require.NotEmpty(t, cookies)
				current.token = cookies[0].Value
				require.Empty(t, dmList(t, s, current))
			case "原地註冊":
				r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token,
					`{"code":"DMREG","pin":"1234","name":"保留對話","job_class_id":100,"level":55}`)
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
			second := s.createSecondCharacter(t, a, "DMALT", "第二角色", 50)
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
			s.membershipRequest(t, a, http.MethodPatch, "/me/characters/"+second.String(), `{"is_active":true}`, http.StatusOK)
			s.membershipRequest(t, a, http.MethodPatch, "/me/session",
				fmt.Sprintf(`{"current_character_id":%q}`, second), http.StatusOK)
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
	alt := s.createSecondCharacter(t, first, "DMALT", "第二角色", 53)
	login, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"code":"DMDUAL","pin":"1234"}`)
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

func TestDirectLifecycle_MergeInheritsStopWithoutTransferringRooms(t *testing.T) {
	s, dc := newDMServerWithDiscord(t)
	src, dst := s.member(t, "DMSRC", 60), s.member(t, "DMDST", 82)
	peer, prior, other := s.member(t, "DMSHARED", 77), s.member(t, "DMPRIOR", 65), s.member(t, "DMOTHER", 80)
	sourceRoom := dmOpen(t, s, src, peer).ID
	s.sendLifecycleMessage(t, src, sourceRoom, "舊私訊")
	targetRoom := dmOpen(t, s, peer, dst).ID
	closedRoom := dmOpen(t, s, prior, src).ID
	dmCall(t, s, prior, http.MethodDelete, "/"+closedRoom, "", 204)
	otherRoom := dmOpen(t, s, dst, other).ID
	dst.token = s.confirmAccountMerge(t, dst, s.accountMergeToken(t, dc, src, dst))
	dmCall(t, s, dst, http.MethodGet, "/"+sourceRoom+"/messages", "", 404)
	history := s.lifecycleHistory(t, peer, sourceRoom)
	require.Len(t, history, 1)
	require.Equal(t, "舊私訊", history[0].Body)
	require.Equal(t, src.characterID, history[0].Sender.ID)
	s.requireLifecycleRoom(t, dst, otherRoom, other.characterID, false)
	s.requireLifecycleRoom(t, other, otherRoom, dst.characterID, false)
	rooms := dmList(t, s, peer)
	require.Len(t, rooms, 2)
	got := make(map[string]uuid.UUID)
	for _, room := range rooms {
		require.True(t, room.Left)
		got[room.ID] = room.Peer.ID
	}
	require.Equal(t, map[string]uuid.UUID{sourceRoom: src.characterID, targetRoom: dst.characterID}, got)
	s.requireDirectClosed(t, dst, peer)
	s.requireDirectClosed(t, dst, prior)
	s.requireDirectClosed(t, prior, dst)
}

func TestDirectLifecycle_ConcurrentMergesInheritPermanentClosure(t *testing.T) {
	s, dc := newDMServerWithDiscord(t)
	a, b := s.member(t, "DMLEFT", 65), s.member(t, "DMRIGHT", 70)
	toA, toB := s.member(t, "DMTOA", 80), s.member(t, "DMTOB", 82)
	room := dmOpen(t, s, a, b).ID
	s.sendLifecycleMessage(t, a, room, "原帳號的私訊")
	tokenA := s.accountMergeToken(t, dc, a, toA)
	tokenB := s.accountMergeToken(t, dc, b, toB)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	type outcome struct {
		token string
		err   error
	}
	merge := func(target partyActor, token string) <-chan outcome {
		t.Helper()
		p, err := s.container.Identity.Resolve(ctx, target.token)
		require.NoError(t, err)
		done := make(chan outcome, 1)
		go func() {
			merged, err := s.container.Identity.ConfirmAccountMerge(ctx, p, identity.ConfirmAccountMergeInput{MergeToken: token})
			done <- outcome{merged.Token, err}
		}()
		return done
	}

	// 兩邊都已開始查同一間房才放鎖，讓後取得鎖的合併必須重讀先前尚未建立的禁止關係。
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM messaging.direct_rooms WHERE id=$1 FOR UPDATE`, room).Scan(&blocker))
	left := merge(toA, tokenA)
	first := s.waitForPartyQueryLock(t, blocker, "messaging.direct_rooms")
	right := merge(toB, tokenB)
	s.waitForPartyQueryLock(t, first, "messaging.direct_rooms")
	require.NoError(t, tx.Commit(ctx))
	mergedA, mergedB := <-left, <-right
	require.NoError(t, mergedA.err)
	require.NoError(t, mergedB.err)
	toA.token, toB.token = mergedA.token, mergedB.token
	for _, target := range []partyActor{toA, toB} {
		require.Empty(t, dmList(t, s, target))
		dmCall(t, s, target, http.MethodGet, "/"+room+"/messages", "", 404)
	}
	s.requireDirectClosed(t, toA, toB)
	s.requireDirectClosed(t, toB, toA)
}

func TestDirectLifecycle_ConsecutivePeerMergesWhileWaiting(t *testing.T) {
	s, dc := newDMServerWithDiscord(t)
	a, b := s.member(t, "CHAINA", 80), s.member(t, "CHAINB", 80)
	x, y, z := s.member(t, "CHAINX", 60), s.member(t, "CHAINY", 60), s.member(t, "CHAINZ", 60)
	other := s.member(t, "CHAINQ", 60)
	first, barrier := dmOpen(t, s, a, x).ID, dmOpen(t, s, a, other).ID
	require.Less(t, first, barrier)
	token := s.accountMergeToken(t, dc, a, b)
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, b.token)
	require.NoError(t, err)
	account := s.membershipAccount(t, a)
	lock := func(room string) (pgx.Tx, int) {
		t.Helper()
		tx, err := s.pool.Begin(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = testkit.Rollback(tx) })
		var pid int
		require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM messaging.direct_rooms WHERE id=$1 FOR UPDATE", room).Scan(&pid))
		return tx, pid
	}
	// 模擬對方合併在同一交易提交的禁止關係與來源狀態。
	inherit := func(tx pgx.Tx, from, to partyActor) string {
		t.Helper()
		source, target := s.membershipAccount(t, from), s.membershipAccount(t, to)
		_, err := tx.Exec(ctx, "UPDATE identity.accounts SET merged_into=$2 WHERE id=$1", source, target)
		require.NoError(t, err)
		id, err := uuid.NewV7()
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `INSERT INTO messaging.direct_rooms
			(id,low_account_id,high_account_id,low_left,high_left,updated_at)
			VALUES ($1,least($2::uuid,$3::uuid),greatest($2::uuid,$3::uuid),true,true,$4)`, id, account, target, s.clk.Now())
		require.NoError(t, err)
		return id.String()
	}
	xy, xpid := lock(first)
	pause, pid := lock(barrier)
	middle := inherit(xy, x, y)
	done := make(chan error, 1)
	go func() {
		merged, err := s.container.Identity.ConfirmAccountMerge(ctx, p, identity.ConfirmAccountMergeInput{MergeToken: token})
		b.token = merged.Token
		done <- err
	}()
	// 第一次快照看不到 A–Y，第二次快照看不到 A–Z。
	s.waitForPartyQueryLock(t, xpid, "messaging.direct_rooms")
	require.NoError(t, xy.Commit(ctx))
	s.waitForPartyQueryLock(t, pid, "messaging.direct_rooms")
	yz, ypid := lock(middle)
	inherit(yz, y, z)
	require.NoError(t, pause.Commit(ctx))
	s.waitForPartyQueryLock(t, ypid, "messaging.direct_rooms")
	require.NoError(t, yz.Commit(ctx))
	require.NoError(t, <-done)
	s.requireDirectClosed(t, b, z)
	s.requireDirectClosed(t, z, b)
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

func TestDirectLifecycle_MergeSkipsGuestPendingPurge(t *testing.T) {
	s, dc := newDMServerWithDiscord(t)
	src, dst := s.member(t, "DMSOURCE", 60), s.member(t, "DMTARGET", 82)
	guest := s.guestActor(t)
	id := dmOpen(t, s, src, guest).ID
	s.logoutBeforeGuest(t, guest)
	s.requireLifecycleRoom(t, src, id, guest.characterID, true)
	token := s.accountMergeToken(t, dc, src, dst)
	target, err := s.container.Identity.Resolve(t.Context(), dst.token)
	require.NoError(t, err)
	tx, err := s.pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var guestID uuid.UUID
	require.NoError(t, tx.QueryRow(t.Context(), `SELECT a.id FROM identity.accounts a
		JOIN identity.characters c ON c.account_id=a.id
		WHERE c.id=$1 AND a.guest_expired_at IS NOT NULL FOR UPDATE OF a`, guest.characterID).Scan(&guestID))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	merged, err := s.container.Identity.ConfirmAccountMerge(ctx, target, identity.ConfirmAccountMergeInput{MergeToken: token})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	dst.token = merged.Token
	require.Empty(t, dmList(t, s, dst))
	var inherited bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM messaging.direct_rooms
		WHERE low_account_id=least($1::uuid,$2::uuid) AND high_account_id=greatest($1::uuid,$2::uuid))`,
		guestID, target.AccountID).Scan(&inherited))
	require.False(t, inherited)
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
