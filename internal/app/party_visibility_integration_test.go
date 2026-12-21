//go:build integration

// 用途：驗證手動隱藏、確認仍在和看房資格的 HTTP 與即時事件契約。

package app_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func (s identityServer) confirmParty(t *testing.T, actor partyActor, id uuid.UUID, want int) result {
	t.Helper()
	r, _ := s.send(t, http.MethodPost, "/parties/"+id.String()+"/liveness", randomIP(), actor.token, "")
	require.Equal(t, want, r.status, string(r.body))
	if want == http.StatusNoContent {
		require.Empty(t, r.body)
	}
	return r
}

func (s identityServer) checkLifecycle(t *testing.T, id uuid.UUID, status, reason, stage string, activity time.Time) {
	t.Helper()
	var gotStatus, gotReason, gotStage string
	var gotAt time.Time
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT status,coalesce(hidden_reason,''),coalesce(idle_stage,''),last_activity_at
        FROM party.parties WHERE id=$1`, id).Scan(&gotStatus, &gotReason, &gotStage, &gotAt))
	require.Equal(t, []string{status, reason, stage}, []string{gotStatus, gotReason, gotStage})
	if !activity.IsZero() {
		require.True(t, activity.Equal(gotAt), "預期活動時間 %s，實際 %s", activity, gotAt)
	}
}

func TestPartyVisibility_Manual(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "HIDEHOST", 80)
	player := s.member(t, "HIDEPLY", 60)
	other := s.member(t, "HIDEOTHR", 60)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
	id := party.ID
	s.apply(t, player, id, "", 201)
	s.patchParty(t, player, id, `{"hidden":true}`, 403)
	s.patchParty(t, lead, id, `{"hidden":null}`, 400)
	rejected := s.patchParty(t, lead, id, `{"hidden":false}`, 409)
	require.Equal(t, "PARTY_VISIBILITY_CONFLICT", problem(t, rejected).Code)
	s.confirmParty(t, partyActor{}, id, 401)
	s.confirmParty(t, other, id, 404)
	s.clk.Advance(time.Minute)
	var detail partyBody
	before := s.outboxCount(t, "parties.changed", id)
	s.patchParty(t, lead, id, `{"hidden":true,"note":"暫停招募"}`, 200).decode(t, &detail)
	require.Equal(t, "HIDDEN", detail.Status)
	s.checkLifecycle(t, id, "HIDDEN", "MANUAL", "", s.clk.Now())
	require.Equal(t, before+1, s.outboxCount(t, "parties.changed", id))
	s.patchParty(t, lead, id, `{"hidden":true}`, 409)
	s.patchParty(t, player, id, `{"hidden":false}`, 404)
	outside, _ := s.send(t, http.MethodGet, "/parties/"+id.String(), randomIP(), other.token, "")
	require.Equal(t, 404, outside.status)
	s.clk.Advance(time.Minute)
	s.confirmParty(t, player, id, 204)
	s.checkLifecycle(t, id, "HIDDEN", "MANUAL", "", s.clk.Now())
	require.Equal(t, detail.Revision+1, s.partyDetail(t, player, id).Revision)
	s.removePartyMember(t, id, player, "me?all=true", 204)
	require.Equal(t, 1, s.chatRevocations(t, player, id))
	s.requireChatDenied(t, player, id)
	s.checkLifecycle(t, id, "HIDDEN", "MANUAL", "", s.clk.Now())
	require.Equal(t, before+1, s.outboxCount(t, "parties.changed", id))
	require.Equal(t, "PARTY_IDLE_ACTION_EXPIRED", problem(t, s.confirmParty(t, player, id, 404)).Code)
	s.clk.Advance(time.Minute)
	s.patchParty(t, lead, id, `{"hidden":false}`, 200)
	s.checkLifecycle(t, id, "RECRUITING", "", "", s.clk.Now())
	require.Equal(t, before+2, s.outboxCount(t, "parties.changed", id))
	require.Equal(t, "RECRUITING", s.partyDetail(t, other, id).Status)
	s.requireChatDenied(t, player, id)
}

func TestPartyVisibility_QuickVisit(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "HVLEAD", 80)
	player := s.member(t, "HVPLAY", 60)
	visitor := s.member(t, "HVLOOK", 60)
	alt := s.leaveAlt(t, visitor, "HVALT")
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`,
		`"requires_password":true`, `"password":"word"`, `"slots":[{},{},{}]`), 201)
	id := party.ID
	s.visitorCaseJoin(t, player, id, "word", 204)
	s.enterQuick(t, s.leaveAlt(t, player, "HVALT2"), id, "", 204)
	s.enterQuick(t, visitor, id, "word", 204)
	s.enterQuick(t, alt, id, "", 204)
	room := realtime.PartyRoom(id)
	ws := dialTestWS(t, s.srv, visitor.token)
	require.Equal(t, "ack", subscribeRoom(t, ws, realtime.RoomPartiesPublic).Op)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	require.Equal(t, "ack", subscribeRoom(t, ws, room).Op)
	s.patchParty(t, lead, id, `{"hidden":true}`, 200)
	revoked := readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
	var data realtime.SubscriptionRevoked
	require.NoError(t, json.Unmarshal(revoked.Data, &data))
	require.True(t, data.Matches(room))
	require.True(t, data.Matches(room+":chat"), "通過密碼進房的看房者有隊聊資格，隱藏時一併撤銷")
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.outbox_events
        WHERE type='subscription.revoked' AND (data->>'room'=$1 OR data->'rooms' @> to_jsonb($1::text))`, room).Scan(&n))
	require.Equal(t, 1, n, "同帳號合併，仍有角色在隊的帳號不撤銷")
	require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, ws, room).Code)
	s.confirmParty(t, visitor, id, 404)
	s.confirmParty(t, player, id, 403)
	s.patchParty(t, lead, id, `{"hidden":false}`, 200)
	require.Equal(t, "ack", subscribeRoom(t, ws, room).Op)
	require.True(t, s.partyDetail(t, visitor, id).Viewer.IsVisitor)
	s.sweepAfter(t, time.Hour)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
	require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, ws, room).Code)
	s.confirmParty(t, lead, id, 204)
	require.Equal(t, "ack", subscribeRoom(t, ws, room).Op)
	s.visitorCaseJoin(t, alt, id, "", 204)
}

func TestPartyVisibility_PasswordUpdatedWhileHidden(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "HIDPASS", 80)
	player := s.member(t, "HIDVIEW", 60)
	room, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), 201)
	s.enterQuick(t, player, room.ID, "", 204)
	for _, change := range []struct{ patch, password string }{
		{`{"requires_password":true,"password":"first"}`, "first"},
		{`{"password":"second"}`, "second"},
	} {
		s.patchParty(t, lead, room.ID, `{"hidden":true}`, 200)
		s.patchParty(t, lead, room.ID, change.patch, 200)
		s.checkLifecycle(t, room.ID, "HIDDEN", "MANUAL", "", time.Time{})
		s.patchParty(t, lead, room.ID, `{"hidden":false}`, 200)
		ws := dialTestWS(t, s.srv, player.token)
		statusRoom := realtime.PartyRoom(room.ID)
		require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, ws, statusRoom).Code)
		detail, _ := s.send(t, http.MethodGet, "/parties/"+room.ID.String(), randomIP(), player.token, "")
		require.Equal(t, http.StatusForbidden, detail.status, string(detail.body))
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, detail).Code)
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, player, room.ID, "", 403)).Code)
		s.enterQuick(t, player, room.ID, change.password, 204)
		require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
		require.Equal(t, "ack", subscribeRoom(t, ws, statusRoom).Op)
	}
}

func TestPartyVisibility_RevokedBeforeClosed(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "WSLEAD", 80)
	member := s.member(t, "WSMEM", 60)
	room, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	s.visitorCaseJoin(t, member, room.ID, "", 204)
	s.sweepAfter(t, 115*time.Minute)
	before := s.partyDetail(t, member, room.ID)
	ws := dialTestWS(t, s.srv, member.token)
	require.Equal(t, "ack", subscribeRoom(t, ws, realtime.RoomPartiesPublic).Op)
	// 暫不派送 outbox，模擬撤銷先於關團事件送達。
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	rooms := []string{realtime.PartyRoom(room.ID), realtime.PartyChatRoom(room.ID)}
	for _, target := range rooms {
		require.Equal(t, "ack", subscribeRoom(t, ws, target).Op)
	}
	s.sweepAfter(t, 5*time.Minute)
	event := readWSUntil(t, ws, func(e realtime.WireEvent) bool {
		require.NotEqual(t, "party.closed", e.Type)
		return e.Type == realtime.EventSubscriptionRevoked
	})
	var revoked realtime.SubscriptionRevoked
	require.NoError(t, json.Unmarshal(event.Data, &revoked))
	require.ElementsMatch(t, rooms, revoked.Rooms)
	require.Equal(t, 1, s.outboxCount(t, "party.closed", room.ID))
	require.NotContains(t, s.notificationTypes(t, member), "party.closed")
	r, _ := s.send(t, http.MethodGet, "/parties/"+room.ID.String(), randomIP(), member.token, "")
	require.Equal(t, 200, r.status, string(r.body))
	var detail struct {
		partyBody
		CloseReason string `json:"close_reason"`
	}
	r.decode(t, &detail)
	require.Equal(t, "CLOSED", detail.Status)
	require.Equal(t, "IDLE_TIMEOUT", detail.CloseReason)
	require.Equal(t, before.Revision+1, detail.Revision)
	require.Equal(t, before.Slots, detail.Slots)
	require.Zero(t, detail.Viewer)
	for _, target := range rooms {
		require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, ws, target).Code)
	}
}

func TestPartyVisibility_LivenessWaitsForSession(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "CHECKNOW", 80)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
	start := s.clk.Now()
	s.sweepAfter(t, time.Hour)
	p, err := s.container.Identity.Resolve(t.Context(), lead.token)
	require.NoError(t, err)
	// 閒置一小時的請求會延展登入，必須同時設定絕對到期時間。
	_, err = s.pool.Exec(t.Context(), `UPDATE identity.sessions SET expires_at=$1, absolute_expires_at=$1 WHERE id=$2`, s.clk.Now().Add(time.Second), p.SessionID)
	require.NoError(t, err)
	r := s.raceOnAccountLock(t, lead, func() result {
		r, _ := s.send(t, http.MethodPost, "/parties/"+party.ID.String()+"/liveness", randomIP(), lead.token, "")
		return r
	}, func() { s.clk.Advance(time.Second) })
	require.Equal(t, http.StatusUnauthorized, r.status, string(r.body))
	s.checkLifecycle(t, party.ID, "HIDDEN", "IDLE", "WARNED", start)
}
