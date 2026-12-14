//go:build integration

// 用途：驗證從訪客登入舊會員帳號時，保留原會員的即時隊伍，處理訪客隊長與跨隊申請。
package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func (s identityServer) logoutBeforeGuest(t *testing.T, member partyActor) {
	t.Helper()
	r, _ := s.send(t, http.MethodPost, "/auth/logout", randomIP(), member.token, "")
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
}

func requireGuestExit(t *testing.T, r result, left bool, cancelled int) {
	t.Helper()
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var response map[string]json.RawMessage
	r.decode(t, &response)
	_, merged := response["guest_merge"]
	require.False(t, merged, "登入結果不應包含 guest_merge")
	end, ok := response["guest_ended"]
	require.True(t, ok, "登入結果缺少 guest_ended")
	require.JSONEq(t, fmt.Sprintf(`{"left_party":%t,"cancelled_applications":%d}`, left, cancelled), string(end))
}

func (s identityServer) checkGuestExitWithMemberSeat(t *testing.T, r result, owner, guest partyActor, keep, removed uuid.UUID) {
	t.Helper()
	requireGuestExit(t, r, true, 0)
	var occupied []uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT array_agg(m.party_id)
        FROM party.party_members m JOIN identity.characters c ON c.id=m.character_id
        WHERE c.account_id=(SELECT account_id FROM identity.characters WHERE id=$1)
        AND m.left_at IS NULL AND m.exclusive`, owner.characterID).Scan(&occupied))
	require.Equal(t, []uuid.UUID{keep}, occupied)
	var ended bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT 1 FROM party.party_members m
		JOIN identity.characters c ON c.id=m.character_id
		JOIN identity.accounts a ON a.id=c.account_id
		WHERE m.party_id=$1 AND m.character_id=$2 AND m.left_at IS NOT NULL
		  AND a.kind='GUEST' AND a.guest_expired_at IS NOT NULL
	)`, removed, guest.characterID).Scan(&ended))
	require.True(t, ended)
	require.NotContains(t, s.notificationTypes(t, owner), "party.member_removed")
	require.NotContains(t, s.notificationTypes(t, owner), "party.member_kicked")
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest.token, "")
	require.Equal(t, http.StatusUnauthorized, me.status)
}

func TestPartyGuestConflict_KeepsDeactivatedMemberSeatWithoutAdoptingGuest(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	subject := uuid.NewString()
	registered, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusOK, registered.status)
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token, `{"code":"OLDMAIN","name":"原會員","job_class_id":100,"level":60}`)
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var ch struct{ ID uuid.UUID }
	created.decode(t, &ch)
	member := partyActor{token: token, characterID: ch.ID}
	raid := s.firstRaidTargetID(t)
	first, _ := s.createParty(t, member, createBody(ch.ID, raid), 201)
	deleted, _ := s.send(t, http.MethodDelete, "/me/characters/"+ch.ID.String(), randomIP(), token, "")
	require.Equal(t, http.StatusNoContent, deleted.status)
	s.logoutBeforeGuest(t, member)
	guest := s.guestActor(t)
	leader := s.member(t, "OLDLEAD", 80)
	other, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	s.visitorCaseJoin(t, guest, other.ID, "", 204)
	res, after := guestDiscordLogin(t, s, dc, guest.token, subject)
	s.checkGuestExitWithMemberSeat(t, res, member, guest, first.ID, other.ID)
	p, err := s.container.Identity.Resolve(t.Context(), after)
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, p.CharacterID)
	require.True(t, s.partyDetail(t, partyActor{token: after, characterID: p.CharacterID}, first.ID).Viewer.IsManager)
	require.Nil(t, s.partyDetail(t, leader, other.ID).Slots[1].Member)
	var reason string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT leave_reason FROM party.party_members WHERE party_id=$1 AND character_id=$2 AND left_at IS NOT NULL`, other.ID, guest.characterID).Scan(&reason))
	require.Equal(t, "GUEST_EXPIRED", reason)
	require.Equal(t, 1, s.outboxCount(t, "party.member_left", other.ID))
	require.Len(t, filter(s.notificationTypes(t, leader), "party.member_left"), 1)
}

func TestPartyGuestConflict_LogsInAsOriginalLeader(t *testing.T) {
	for _, tc := range []struct {
		name    string
		invites bool
		want    int
	}{
		{"開啟隊伍通知", true, 1},
		{"關閉隊伍通知", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.quickLoginMember(t, "OWNROOM", 80)
			pref, _ := s.send(t, http.MethodPut, "/me/notification-preferences", randomIP(), leader.token,
				fmt.Sprintf(`{"party_invites":%t,"application_status":true,"discord_dm":false,"marketing":false}`, tc.invites))
			require.Equal(t, 200, pref.status, string(pref.body))
			room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
				`"kind":"QUICK"`, `"slots":[{},{}]`), 201)
			s.logoutBeforeGuest(t, leader)
			guest := s.guestActor(t)
			s.visitorCaseJoin(t, guest, room.ID, "", 204)
			before := s.notificationTypes(t, leader)
			res, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"code":"OWNROOM","pin":"1234"}`)
			requireGuestExit(t, res, true, 0)
			leader.token = cookies[0].Value
			after := s.partyDetail(t, leader, room.ID)
			require.True(t, after.Viewer.IsManager)
			require.Nil(t, after.Slots[1].Member)
			notes := s.notificationTypes(t, leader)
			require.Len(t, notes, len(before)+tc.want)
			require.Len(t, filter(notes, "party.member_left"), tc.want)
			require.NotContains(t, notes, "party.member_removed")
			var count int
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM messaging.notifications n
				JOIN identity.characters c ON c.account_id=n.account_id
				WHERE c.id=$1 AND n.type='party.member_left' AND n.data->>'party_id'=$2
				AND n.data->>'reason'='GUEST_EXPIRED' AND n.actor_character_id=$3`,
				leader.characterID, room.ID.String(), guest.characterID).Scan(&count))
			require.Equal(t, tc.want, count)
			require.Equal(t, 1, s.outboxCount(t, "party.member_left", room.ID))
			require.Equal(t, 1, s.partyRevocations(t, room.ID, guest))
			require.Zero(t, s.partyRevocations(t, room.ID, leader))
		})
	}
}

func TestPartyGuestConflict_LeaderHandsOffOrCloses(t *testing.T) {
	for _, handoff := range []bool{true, false} {
		t.Run(map[bool]string{true: "依席位接任", false: "無人可接"}[handoff], func(t *testing.T) {
			s := newIdentityServer(t)
			raid := s.firstRaidTargetID(t)
			owner := s.quickLoginMember(t, "OLDUSER", 60)
			first, _ := s.createParty(t, owner, createBody(owner.characterID, raid), 201)
			s.logoutBeforeGuest(t, owner)
			guest := s.guestActor(t)
			source, err := s.container.Identity.Resolve(t.Context(), guest.token)
			require.NoError(t, err)
			room := s.approvalParty(t, guest, raid, `"kind":"QUICK"`, `"slots":[{},{},{},{}]`)
			s.editSlot(t, guest, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[1].ID), `{"placeholder_label":"保留"}`, 200)
			successor := s.member(t, "NEXTMEM", 60)
			last := s.member(t, "LASTMEM", 80)
			var pending applicationBody
			if handoff {
				for _, a := range []partyActor{successor, last} {
					app, _ := s.apply(t, a, room.ID, "", 201)
					s.review(t, guest, room.ID, app.ID, "accept", 200)
				}
				require.Equal(t, successor.characterID, s.partyDetail(t, successor, room.ID).Slots[2].Member.Character.ID)
			} else {
				pending, _ = s.apply(t, successor, room.ID, "", 201)
				s.enterQuick(t, last, room.ID, "", 204)
			}
			before := s.notificationTypes(t, successor)
			// 有人接任時保留原發言者，關團才刪除整隊訊息。
			key := uuid.New()
			var messageID int64
			require.NoError(t, s.pool.QueryRow(t.Context(), `INSERT INTO messaging.chat_messages
				(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
				VALUES ('PARTY',$1,$2,$3,' 訪客原文 ',$4) RETURNING id`, room.ID, guest.characterID, key, s.clk.Now()).Scan(&messageID))
			_, err = s.pool.Exec(t.Context(), `INSERT INTO messaging.chat_messages
				(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
				VALUES ('PARTY',$1,$2,gen_random_uuid(),'另一位玩家',$3),
				('PARTY',$4,$5,gen_random_uuid(),'另一支隊伍',$3)`, room.ID, last.characterID, s.clk.Now(), first.ID, owner.characterID)
			require.NoError(t, err)
			res, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"code":"OLDUSER","pin":"1234"}`)
			s.checkGuestExitWithMemberSeat(t, res, owner, guest, first.ID, room.ID)
			var remaining int
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, first.ID).Scan(&remaining))
			require.Equal(t, 1, remaining)
			h, _ := s.send(t, http.MethodGet, "/parties/"+room.ID.String()+"/messages", randomIP(), cookies[0].Value, "")
			require.Equal(t, 404, h.status)
			leaveReason := "PARTY_CLOSED"
			if handoff {
				leaveReason = "GUEST_EXPIRED"
			}
			var history bool
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS (
				SELECT 1 FROM party.party_members
				WHERE party_id=$1 AND id=$2 AND character_id=$3 AND role='LEADER'
				  AND joined_at=$4 AND left_at IS NOT NULL AND leave_reason=$5
			)`, room.ID, room.Slots[0].Member.MemberID, guest.characterID, room.Slots[0].Member.JoinedAt, leaveReason).Scan(&history))
			require.True(t, history)
			var revoked int
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.outbox_events
				WHERE type='subscription.revoked' AND room=$1 AND data->'rooms' @> jsonb_build_array($2::text,$3::text)`,
				"account:"+source.AccountID.String(), "party:"+room.ID.String(), "party:"+room.ID.String()+":chat").Scan(&revoked))
			require.Equal(t, 1, revoked)
			if handoff {
				var kept bool
				require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS (
					SELECT 1 FROM messaging.chat_messages WHERE channel_id=$1 AND sender_character_id=$2
					AND id=$3 AND client_msg_id=$4 AND body=' 訪客原文 ' AND created_at=$5
				)`, room.ID, guest.characterID, messageID, key, s.clk.Now()).Scan(&kept))
				require.True(t, kept)
				after := s.partyDetail(t, successor, room.ID)
				require.True(t, after.Viewer.IsManager)
				require.Nil(t, after.Slots[0].Member)
				require.Equal(t, "LEADER", after.Slots[2].Member.Role)
				require.Equal(t, "MEMBER", after.Slots[3].Member.Role)
				require.Equal(t, before, s.notificationTypes(t, successor))
				require.Equal(t, 1, s.outboxCount(t, "party.member_left", room.ID))
				return
			}
			var status, reason string
			var active, visits int
			var revision int64
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT status, close_reason, revision,
                (SELECT count(*) FROM party.party_members WHERE party_id=p.id AND left_at IS NULL),
                (SELECT count(*) FROM party.party_visitors WHERE party_id=p.id)
                FROM party.parties p WHERE id=$1`, room.ID).Scan(&status, &reason, &revision, &active, &visits))
			require.Equal(t, "CLOSED", status)
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, room.ID).Scan(&remaining))
			require.Zero(t, remaining)
			require.Equal(t, "LEADER_EXPIRED", reason)
			require.Zero(t, active)
			require.Zero(t, visits)
			require.Equal(t, 1, s.outboxCount(t, "party.closed", room.ID))
			var target, data string
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT room,data::text FROM platform.outbox_events
				WHERE type='party.closed' AND data->>'party_id'=$1`, room.ID.String()).Scan(&target, &data))
			require.Equal(t, "party:"+room.ID.String(), target)
			require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"revision":%d,"close_reason":"LEADER_EXPIRED"}`, room.ID, revision), data)
			require.Zero(t, s.outboxCount(t, "party.member_left", room.ID))
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.outbox_events e
				JOIN identity.characters c ON e.room='account:'||c.account_id::text
				WHERE c.id=$1 AND e.type='subscription.revoked' AND e.data->>'room'=$2`, last.characterID, "party:"+room.ID.String()).Scan(&revoked))
			require.Equal(t, 1, revoked)
			st, why := s.applicationStatus(t, pending.ID)
			require.Equal(t, "CANCELLED", st)
			require.NotNil(t, why)
			require.Equal(t, "PARTY_CLOSED", *why)
			require.Len(t, filter(s.notificationTypes(t, successor), "party.application_auto_cancelled"), 1)
		})
	}
}

func TestPartyGuestConflict_MemberApplicationsSurviveGuestExit(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	raid := s.firstRaidTargetID(t)
	subject := uuid.NewString()
	registered, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, 200, registered.status)
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token, `{"code":"WAITMAIN","name":"候補","job_class_id":100,"level":60}`)
	require.Equal(t, 201, created.status)
	var ch struct{ ID uuid.UUID }
	created.decode(t, &ch)
	member := partyActor{token: token, characterID: ch.ID}
	leader := s.member(t, "WAITLEAD", 80)
	live := s.approvalParty(t, leader, raid)
	future := s.approvalParty(t, leader, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	pend, _ := s.apply(t, member, live.ID, "", 201)
	keep, _ := s.apply(t, member, future.ID, "", 201)
	deleted, _ := s.send(t, http.MethodDelete, "/me/characters/"+ch.ID.String(), randomIP(), token, "")
	require.Equal(t, 204, deleted.status)
	s.logoutBeforeGuest(t, member)
	guest := s.guestActor(t)
	room, _ := s.createParty(t, guest, createBody(guest.characterID, raid), 201)
	res, after := guestDiscordLogin(t, s, dc, guest.token, subject)
	requireGuestExit(t, res, true, 0)
	for _, app := range []applicationBody{pend, keep} {
		status, reason := s.applicationStatus(t, app.ID)
		require.Equal(t, "PENDING", status)
		require.Nil(t, reason)
	}
	require.NotContains(t, s.notificationTypes(t, member), "party.application_auto_cancelled")
	detail, _ := s.send(t, http.MethodGet, "/parties/"+room.ID.String(), randomIP(), after, "")
	require.Equal(t, http.StatusNotFound, detail.status, string(detail.body))
	require.Equal(t, 1, s.outboxCount(t, "party.closed", room.ID))
}

func TestPartyGuestConflict_ExistingMemberCancelsGuestApplication(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "OTHERAPP", 80)
	owner := s.quickLoginMember(t, "OWNWAIT", 60)
	raid := s.firstRaidTargetID(t)
	first, _ := s.createParty(t, owner, createBody(owner.characterID, raid), 201)
	s.logoutBeforeGuest(t, owner)
	guest := s.guestActor(t)
	room := s.approvalParty(t, leader, raid, `"slots":[{},{}]`)
	pending, _ := s.apply(t, guest, room.ID, "", 201)
	require.Equal(t, "PENDING", pending.Status)
	// 隊長先讀到訪客的申請，在取得第一把帳號鎖之前，訪客完成登入並取消原申請。
	var leaderFirst bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT a.account_id < b.account_id
		FROM identity.characters a, identity.characters b WHERE a.id=$1 AND b.id=$2`,
		leader.characterID, guest.characterID).Scan(&leaderFirst))
	require.True(t, leaderFirst)
	review := s.raceOnAccountLock(t, leader, func() result {
		r, _ := s.send(t, http.MethodPatch, fmt.Sprintf("/parties/%s/applications/%s", room.ID, pending.ID),
			randomIP(), leader.token, `{"action":"accept"}`)
		return r
	}, func() {
		res, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"code":"OWNWAIT","pin":"1234"}`)
		requireGuestExit(t, res, false, 1)
		owner.token = cookies[0].Value
	})
	require.Equal(t, http.StatusConflict, review.status, string(review.body))
	require.Equal(t, "PARTY_APPLICATION_NOT_PENDING", problem(t, review).Code)
	require.Zero(t, s.outboxCount(t, "party.member_joined", room.ID))
	require.NotContains(t, s.notificationTypes(t, owner), "party.application_auto_cancelled")
	require.NotContains(t, s.notificationTypes(t, guest), "party.application_auto_cancelled")
	require.True(t, s.partyDetail(t, owner, first.ID).Viewer.IsManager)
	var kept bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT 1 FROM party.party_applications
		WHERE party_id=$1 AND id=$2 AND character_id=$3 AND status='CANCELLED'
		  AND cancel_reason='GUEST_EXPIRED' AND decided_at IS NOT NULL
	)`, room.ID, pending.ID, guest.characterID).Scan(&kept))
	require.True(t, kept)
	require.NotContains(t, s.notificationTypes(t, owner), "party.member_removed")
}

func TestPartyGuestConflict_GuestRemovedWhileLoggingIn(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	owner := s.member(t, "FORMMEM", 60)
	subject := s.bindPartyMergeSource(t, owner)
	s.logoutBeforeGuest(t, owner)
	leader := s.member(t, "FORMLDR", 80)
	guest := s.guestActor(t)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	joined, _ := s.apply(t, guest, room.ID, "", 201)
	require.Equal(t, "ACCEPTED", joined.Status)

	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.parties WHERE id=$1 FOR UPDATE`, room.ID).Scan(&blocker))
	done := make(chan result, 1)
	go func() {
		res, _ := guestDiscordLogin(t, s, dc, guest.token, subject)
		done <- res
	}()
	s.waitForPartyQueryLock(t, blocker, "party.parties")
	// 模擬已取得隊伍鎖的隊長先移出訪客。登入取得鎖後不能重複移出或覆寫原因。
	tag, err := tx.Exec(ctx, `UPDATE party.party_members SET left_at=$1,leave_reason='KICKED'
		WHERE party_id=$2 AND character_id=$3 AND left_at IS NULL`, s.clk.Now(), room.ID, guest.characterID)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	require.NoError(t, tx.Commit(ctx))
	select {
	case res := <-done:
		requireGuestExit(t, res, false, 0)
	case <-time.After(10 * time.Second):
		t.Fatal("等待登入逾時")
	}
	var reason string
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT leave_reason FROM party.party_members
		WHERE party_id=$1 AND character_id=$2`, room.ID, guest.characterID).Scan(&reason))
	require.Equal(t, "KICKED", reason)
	require.NotContains(t, s.notificationTypes(t, owner), "party.member_removed")
	require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
	require.Zero(t, s.outboxCount(t, "party.member_left", room.ID))
}

func TestPartyGuestConflict_RollbackKeepsGuestLeader(t *testing.T) {
	s := newIdentityServer(t)
	owner := s.quickLoginMember(t, "MERGERB", 60)
	raid := s.firstRaidTargetID(t)
	first, _ := s.createParty(t, owner, createBody(owner.characterID, raid), 201)
	s.logoutBeforeGuest(t, owner)
	guest := s.guestActor(t)
	room := s.approvalParty(t, guest, raid)
	pending, _ := s.apply(t, s.member(t, "STILLAPP", 70), room.ID, "", 201)
	ctx := t.Context()
	ws := dialTestWS(t, s.srv, guest.token)
	require.Equal(t, "ack", sendChat(t, ws, "party:"+room.ID.String()+":chat", uuid.NewString(), "登入前的對話").Op)
	_, err := s.pool.Exec(ctx, `CREATE FUNCTION identity.reject_guest_exit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '拒絕登入提交'; END $$`)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `CREATE CONSTRAINT TRIGGER reject_guest_exit AFTER INSERT ON identity.sessions
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION identity.reject_guest_exit()`)
	require.NoError(t, err)
	login := func() result {
		res, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"code":"MERGERB","pin":"1234"}`)
		return res
	}
	res := login()
	require.Equal(t, http.StatusInternalServerError, res.status)
	require.Empty(t, res.header.Get("X-Oneshort-Session"))
	require.Equal(t, room, s.partyDetail(t, guest, room.ID))
	history := s.partyMessages(t, guest, room.ID)
	require.Len(t, history, 1)
	require.Equal(t, "登入前的對話", history[0].Body)
	require.Equal(t, guest.characterID, history[0].Sender.ID)
	st, _ := s.applicationStatus(t, pending.ID)
	require.Equal(t, "PENDING", st)
	require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
	require.Zero(t, s.partyRevocations(t, room.ID, guest))
	require.NotContains(t, s.notificationTypes(t, owner), "party.member_removed")
	_, err = s.pool.Exec(ctx, `DROP TRIGGER reject_guest_exit ON identity.sessions`)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `DROP FUNCTION identity.reject_guest_exit()`)
	require.NoError(t, err)
	s.checkGuestExitWithMemberSeat(t, login(), owner, guest, first.ID, room.ID)
}
