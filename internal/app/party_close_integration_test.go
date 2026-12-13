//go:build integration

// 用途：驗證隊長解散時的授權、離隊紀錄、通知與訂閱，以及並行和提交失敗的結果。

package app_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func (s identityServer) disbandParty(t *testing.T, actor partyActor, id uuid.UUID, want int) result {
	t.Helper()
	r, _ := s.send(t, http.MethodDelete, "/parties/"+id.String(), randomIP(), actor.token, "")
	require.Equal(t, want, r.status, string(r.body))
	if want == http.StatusNoContent {
		require.Empty(t, r.body)
	}
	return r
}

func TestPartyClose_LeaderEndsAllSeatsAndNotifiesEachAccountOnce(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CLLEAD", 80)
	player := s.member(t, "CLPLAY", 60)
	alt := s.leaveAlt(t, player, "CLALT")
	own := s.leaveAlt(t, leader, "CLOWN")
	pending := s.member(t, "CLWAIT", 60)
	room := s.approvalParty(t, leader, raid, `"slots":[{},{},{},{},{},{}]`)
	for _, actor := range []partyActor{player, alt} {
		app, _ := s.apply(t, actor, room.ID, "", 201)
		s.review(t, leader, room.ID, app.ID, "accept", 200)
	}
	s.editSlot(t, leader, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[3].ID),
		fmt.Sprintf(`{"character_id":%q}`, own.characterID), 200)
	s.editSlot(t, leader, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[4].ID),
		`{"placeholder_label":"保留"}`, 200)
	var pendingIDs []uuid.UUID
	for _, actor := range []partyActor{pending, s.leaveAlt(t, pending, "CLWAIT2")} {
		app, _ := s.apply(t, actor, room.ID, "", 201)
		require.Equal(t, "PENDING", app.Status)
		pendingIDs = append(pendingIDs, app.ID)
	}
	before := s.partyDetail(t, leader, room.ID)
	listEvents := s.outboxCount(t, "parties.changed", room.ID)
	updates := s.outboxCount(t, "party.updated", room.ID)
	checkDirect := s.watchPartyRevocations(t, room.ID, player)
	s.clk.Advance(time.Minute)
	s.disbandParty(t, leader, room.ID, 204)
	checkDirect(1)

	ctx := t.Context()
	var closed bool
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT status='CLOSED' AND close_reason='LEADER_CLOSED'
		AND revision=$2 AND closed_at=$3 AND updated_at=$3 FROM party.parties WHERE id=$1`,
		room.ID, before.Revision+1, s.clk.Now()).Scan(&closed))
	require.True(t, closed)
	for _, slot := range before.Slots[:5] {
		require.NotNil(t, slot.Member)
		var ended bool
		require.NoError(t, s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM party.party_members
			WHERE party_id=$1 AND id=$2 AND slot_id=$3 AND left_at=$4 AND leave_reason='PARTY_CLOSED'
				AND NOT quick_password_verified AND (character_id IS NULL OR (member_count_at_leave=5 AND left_revision=$5)))`,
			room.ID, slot.Member.MemberID, slot.ID, s.clk.Now(), before.Revision+1).Scan(&ended))
		require.True(t, ended, "席位 %d", slot.SlotOrder)
	}
	for _, actor := range []partyActor{leader, player} {
		history := s.partyHistory(t, actor, "")
		require.Len(t, history.Items, 1)
		require.Equal(t, 5, history.Items[0].MemberCount)
		require.Equal(t, 1, s.partyRevocations(t, room.ID, actor))
	}
	require.NotContains(t, s.notificationTypes(t, leader), "party.closed")
	require.Len(t, filter(s.notificationTypes(t, player), "party.closed"), 1)
	require.NotContains(t, s.notificationTypes(t, pending), "party.closed")
	var note string
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT data::text FROM messaging.notifications
		WHERE type='party.closed' AND actor_character_id=$1`, leader.characterID).Scan(&note))
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"close_reason":"LEADER_CLOSED"}`, room.ID), note)
	require.Len(t, filter(s.notificationTypes(t, pending), "party.application_auto_cancelled"), 2)
	for _, id := range pendingIDs {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "CANCELLED", status)
		require.NotNil(t, reason)
		require.Equal(t, "PARTY_CLOSED", *reason)
		require.NoError(t, s.pool.QueryRow(ctx, `SELECT data::text FROM messaging.notifications
			WHERE type='party.application_auto_cancelled' AND data->>'application_id'=$1`, id.String()).Scan(&note))
		require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"application_id":%q,"reason":"PARTY_CLOSED"}`, room.ID, id), note)
	}
	require.Equal(t, 1, s.outboxCount(t, "party.closed", room.ID))
	require.Zero(t, s.outboxCount(t, "party.member_left", room.ID))
	require.Equal(t, updates, s.outboxCount(t, "party.updated", room.ID))
	require.Equal(t, listEvents+1, s.outboxCount(t, "parties.changed", room.ID))
	var event string
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT data::text FROM platform.outbox_events
		WHERE type='party.closed' AND room=$1`, "party:"+room.ID.String()).Scan(&event))
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"revision":%d,"close_reason":"LEADER_CLOSED"}`, room.ID, before.Revision+1), event)
	s.createParty(t, leader, createBody(leader.characterID, raid), 201)
	s.createParty(t, alt, createBody(alt.characterID, raid), 201)
}

func TestPartyClose_AuthorizationAndHiddenParty(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.guestActor(t)
	player := s.member(t, "CLMEM", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	s.apply(t, player, room.ID, "", 201)
	r, _ := s.send(t, http.MethodDelete, "/parties/invalid", randomIP(), leader.token, "")
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	publicRevision := s.partyDetail(t, leader, room.ID).Revision
	require.Equal(t, "ACCESS_SESSION_REQUIRED", problem(t, s.disbandParty(t, partyActor{}, room.ID, 401)).Code)
	require.Equal(t, "ACCESS_FORBIDDEN", problem(t, s.disbandParty(t, player, room.ID, 403)).Code)
	require.Equal(t, publicRevision, s.partyDetail(t, leader, room.ID).Revision)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, s.disbandParty(t, leader, uuid.New(), 404)).Code)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN', hidden_reason='IDLE',
		idle_stage='FINAL_WARNED' WHERE id=$1`, room.ID)
	require.NoError(t, err)
	listEvents := s.outboxCount(t, "parties.changed", room.ID)
	hiddenRevision := s.partyDetail(t, leader, room.ID).Revision
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, s.disbandParty(t, player, room.ID, 404)).Code)
	require.Equal(t, hiddenRevision, s.partyDetail(t, leader, room.ID).Revision)
	require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
	s.disbandParty(t, leader, room.ID, 204)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, s.disbandParty(t, leader, room.ID, 404)).Code)
	var closed bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT status='CLOSED' AND hidden_reason IS NULL AND idle_stage IS NULL
		FROM party.parties WHERE id=$1`, room.ID).Scan(&closed))
	require.True(t, closed)
	require.Equal(t, listEvents, s.outboxCount(t, "parties.changed", room.ID))
	require.Equal(t, 1, s.outboxCount(t, "party.closed", room.ID))
}

func TestPartyClose_ConcurrentRequests(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CLCON", 80)
	player := s.member(t, "CLPEER", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	s.apply(t, player, room.ID, "", 201)
	results := make([]result, 2)
	testkit.RunConcurrently(len(results), func(i int) error {
		results[i], _ = s.send(t, http.MethodDelete, "/parties/"+room.ID.String(), randomIP(), leader.token, "")
		return nil
	})
	require.ElementsMatch(t, []int{204, 404}, []int{results[0].status, results[1].status})
	for _, r := range results {
		if r.status == 404 {
			require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
		}
	}
	require.Equal(t, 1, s.outboxCount(t, "party.closed", room.ID))
	require.Equal(t, 1, s.partyRevocations(t, room.ID, player))
	require.Len(t, filter(s.notificationTypes(t, player), "party.closed"), 1)
}

func TestPartyClose_QuickPartyClearsVisitsAndGrants(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CLHOST", 80)
	player := s.member(t, "CLMAIN", 60)
	visitor := s.member(t, "CLVIEW", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"slots":[{},{},{}]`, `"requires_password":true`, `"password":"pass"`), 201)
	r, _ := s.send(t, http.MethodPost, "/parties/"+room.ID.String()+"/password-checks", randomIP(), visitor.token, `{"password":"pass"}`)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	s.enterQuick(t, visitor, room.ID, "pass", 204)
	s.enterQuick(t, s.leaveAlt(t, visitor, "CLVIEW2"), room.ID, "", 204)
	s.visitorCaseJoin(t, player, room.ID, "pass", 204)
	s.enterQuick(t, s.leaveAlt(t, player, "CLOTHER"), room.ID, "", 204)
	checkAccess := func(visits, grants, verified int) {
		t.Helper()
		var v, g, m int
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT
			(SELECT count(*) FROM party.party_visitors WHERE party_id=$1),
			(SELECT count(*) FROM party.party_password_grants WHERE party_id=$1),
			(SELECT count(*) FROM party.party_members WHERE party_id=$1 AND quick_password_verified)`,
			room.ID).Scan(&v, &g, &m))
		require.Equal(t, visits, v)
		require.Equal(t, grants, g)
		require.Equal(t, verified, m)
	}
	checkAccess(3, 1, 1)
	s.disbandParty(t, leader, room.ID, 204)
	checkAccess(0, 0, 0)
	require.Equal(t, 1, s.partyRevocations(t, room.ID, player))
	require.Zero(t, s.partyRevocations(t, room.ID, visitor))
	require.Len(t, filter(s.notificationTypes(t, player), "party.closed"), 1)
	require.NotContains(t, s.notificationTypes(t, visitor), "party.closed")
	for _, actor := range []partyActor{visitor, player} {
		var single int
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.outbox_events e
			JOIN identity.characters c ON e.room='account:'||c.account_id::text
			WHERE c.id=$1 AND e.type='subscription.revoked' AND e.data->>'room'=$2`,
			actor.characterID, "party:"+room.ID.String()).Scan(&single))
		if actor == visitor {
			require.Equal(t, 1, single)
		} else {
			require.Zero(t, single)
		}
	}
}

func TestPartyClose_CommitFailureKeepsMembershipAndChat(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CLROLL", 80)
	player := s.member(t, "CLKICK", 60)
	applicant := s.member(t, "CLPEND", 60)
	room := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{},{}]`)
	app, _ := s.apply(t, player, room.ID, "", 201)
	s.review(t, leader, room.ID, app.ID, "accept", 200)
	waiting, _ := s.apply(t, applicant, room.ID, "", 201)
	visitor := s.guestActor(t)
	s.enterQuick(t, visitor, room.ID, "", 204)
	ws := dialTestWS(t, s.srv, player.token)
	require.Equal(t, "ack", sendChat(t, ws, "party:"+room.ID.String()+":chat", uuid.NewString(), "保留原文").Op)
	before := s.partyDetail(t, leader, room.ID)
	notes := s.notificationTypes(t, player)
	checkDirect := s.watchPartyRevocations(t, room.ID, player)
	ctx := t.Context()
	var events int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&events))
	_, err := s.pool.Exec(ctx, `CREATE FUNCTION party.reject_closure() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '拒絕關團提交'; END $$`)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `CREATE CONSTRAINT TRIGGER reject_closure AFTER UPDATE ON party.parties
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.status='CLOSED') EXECUTE FUNCTION party.reject_closure()`)
	require.NoError(t, err)
	r := s.disbandParty(t, leader, room.ID, 500)
	require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
	checkDirect(0)
	require.Equal(t, before, s.partyDetail(t, leader, room.ID))
	require.True(t, s.partyDetail(t, visitor, room.ID).Viewer.IsVisitor)
	require.Equal(t, notes, s.notificationTypes(t, player))
	require.NotContains(t, s.notificationTypes(t, applicant), "party.application_auto_cancelled")
	status, reason := s.applicationStatus(t, waiting.ID)
	require.Equal(t, "PENDING", status)
	require.Nil(t, reason)
	history := s.partyMessages(t, player, room.ID)
	require.Len(t, history, 1)
	require.Equal(t, "保留原文", history[0].Body)
	var after int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&after))
	require.Equal(t, events, after)
}

func TestPartyClose_SessionExpiresWhileWaitingForAccount(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CLEXP", 80)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, leader.token)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `UPDATE identity.sessions SET expires_at=$1 WHERE id=$2`, s.clk.Now().Add(time.Second), p.SessionID)
	require.NoError(t, err)
	r := s.raceOnAccountLock(t, leader, func() result {
		r, _ := s.send(t, http.MethodDelete, "/parties/"+room.ID.String(), randomIP(), leader.token, "")
		return r
	}, func() { s.clk.Advance(time.Second) })
	require.Equal(t, http.StatusUnauthorized, r.status, string(r.body))
	require.Equal(t, "ACCESS_SESSION_REQUIRED", problem(t, r).Code)
	require.Equal(t, room.Status, s.partyDetail(t, partyActor{}, room.ID).Status)
	require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
}

func TestPartyClose_WaitsForInFlightChat(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CLCHAT", 80)
	player := s.member(t, "CLSEND", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	s.apply(t, player, room.ID, "", 201)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.party_members
		WHERE party_id=$1 AND character_id=$2 FOR SHARE`, room.ID, player.characterID).Scan(&blocker))
	_, err = tx.Exec(ctx, `INSERT INTO messaging.chat_messages
		(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
		VALUES ('PARTY',$1,$2,gen_random_uuid(),'關團前的訊息',$3)`, room.ID, player.characterID, s.clk.Now())
	require.NoError(t, err)
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodDelete, "/parties/"+room.ID.String(), randomIP(), leader.token, "")
		done <- r
	}()
	s.waitForPartyQueryLock(t, blocker, "party.party_members")
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-done:
		require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	case <-time.After(6 * time.Second):
		t.Fatal("等待關團逾時")
	}
	var count int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, room.ID).Scan(&count))
	require.Zero(t, count)
}
