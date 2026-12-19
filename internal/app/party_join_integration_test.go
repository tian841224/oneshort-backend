//go:build integration

// 用途：透過 HTTP 驗證快速加入、重送、被踢上限、活動排他及申請連動。

package app_test

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPartyDirectJoin(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "JOINLEAD", 80)
	a := s.member(t, "JOINPLAY", 60)
	other := s.member(t, "JOINOTHR", 80)
	pending := s.approvalParty(t, other, raid)
	app, _ := s.apply(t, a, pending.ID, "", 201)
	quick, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`, `"slots":[{},{}]`, `"requires_password":true`, `"password":"pass"`), 201)
	join := func(p partyBody, extra string, want int) result {
		t.Helper()
		r, _ := s.send(t, http.MethodPost, "/parties/"+p.ID.String()+"/members", randomIP(), a.token, fmt.Sprintf(`{"character_id":%q%s}`, a.characterID, extra))
		require.Equal(t, want, r.status, string(r.body))
		return r
	}
	require.Equal(t, "PARTY_JOIN_METHOD_INVALID", problem(t, join(pending, "", 409)).Code)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, join(quick, "", 403)).Code)
	require.Equal(t, "PARTY_PASSWORD_INCORRECT", problem(t, join(quick, `,"password":"bad"`, 403)).Code)
	join(quick, `,"password":"pass"`, 204)
	join(quick, "", 204)
	got := s.partyDetail(t, a, quick.ID)
	require.Equal(t, "ACTIVE", got.Status)
	require.Equal(t, quick.Revision+1, got.Revision)
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", quick.ID))
	require.NotContains(t, s.notificationTypes(t, a), "party.status_changed")
	st, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", st)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	var count int
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT count(*) FROM party.party_applications WHERE party_id=$1", quick.ID).Scan(&count))
	require.Zero(t, count)
	second := s.member(t, "JOINNEXT", 80)
	conflict, _ := s.createParty(t, second, createBody(second.characterID, raid, `"kind":"QUICK"`), 201)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, join(conflict, "", 409)).Code)
}

func TestPartyKickLimit(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "LIMLEAD", 80)
	a := s.member(t, "LIMPLAY", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`), 201)
	join := func() result {
		r, _ := s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/members", randomIP(), a.token, fmt.Sprintf(`{"character_id":%q}`, a.characterID))
		return r
	}
	for range 3 {
		s.enterQuick(t, a, pb.ID, "", http.StatusNoContent)
		r := join()
		require.Equal(t, 204, r.status, string(r.body))
		var id string
		require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT id::text FROM party.party_members WHERE party_id=$1 AND left_at IS NULL AND role='MEMBER'", pb.ID).Scan(&id))
		s.removePartyMember(t, pb.ID, leader, id, 204)
	}
	a = s.leaveAlt(t, a, "LIMALT")
	require.Equal(t, "PARTY_KICK_LIMIT_REACHED", problem(t, s.enterQuick(t, a, pb.ID, "", http.StatusForbidden)).Code)
	r := join()
	require.Equal(t, 403, r.status)
	require.Equal(t, "PARTY_KICK_LIMIT_REACHED", problem(t, r).Code)
	require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, s.quickJoin(t, a, "{}", 409)).Code)
	r, _ = s.send(t, http.MethodPatch, "/parties/"+pb.ID.String(), randomIP(), leader.token, `{"requires_approval":true}`)
	require.Equal(t, 200, r.status, string(r.body))
	_, r = s.apply(t, a, pb.ID, "", 403)
	require.Equal(t, "PARTY_KICK_LIMIT_REACHED", problem(t, r).Code)
}

func TestPartyDirectJoinConcurrent(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "JOINCONC", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	var wg sync.WaitGroup
	statuses := make([]int, 4)
	start := make(chan struct{})
	for i := range statuses {
		a := s.member(t, fmt.Sprintf("JOINC%02d", i), 60)
		wg.Go(func() {
			<-start
			r, _ := s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/members", randomIP(), a.token, fmt.Sprintf(`{"character_id":%q}`, a.characterID))
			statuses[i] = r.status
		})
	}
	close(start)
	wg.Wait()
	require.ElementsMatch(t, []int{204, 409, 409, 409}, statuses)
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", pb.ID))
}

func TestPartyKickLimitBlocksPendingReview(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "KREVLEAD", 80)
	a := s.member(t, "KREVMAIN", 60)
	alt := s.leaveAlt(t, a, "KREVALT")
	p := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{},{}]`)
	pending, _ := s.apply(t, alt, p.ID, "", 201)
	for range 3 {
		app, _ := s.apply(t, a, p.ID, "", 201)
		s.review(t, leader, p.ID, app.ID, "accept", 200)
		var id string
		require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT id::text FROM party.party_members WHERE party_id=$1 AND left_at IS NULL AND role='MEMBER'", p.ID).Scan(&id))
		s.removePartyMember(t, p.ID, leader, id, 204)
	}
	before := s.partyDetail(t, leader, p.ID)
	_, r := s.review(t, leader, p.ID, pending.ID, "accept", 403)
	require.Equal(t, "PARTY_KICK_LIMIT_REACHED", problem(t, r).Code)
	status, _ := s.applicationStatus(t, pending.ID)
	require.Equal(t, "PENDING", status)
	require.Equal(t, before, s.partyDetail(t, leader, p.ID))
}

func TestPartyDirectJoinRejectsForeignCharacter(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "OWNLEAD", 80)
	victim := s.member(t, "OWNPLAY", 60)
	other := s.approvalParty(t, s.member(t, "OWNOTHER", 80), raid)
	pending, _ := s.apply(t, victim, other.ID, "", 201)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`), 201)
	before := s.partyDetail(t, leader, pb.ID)
	r, _ := s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/members", randomIP(), leader.token, fmt.Sprintf(`{"character_id":%q}`, victim.characterID))
	require.Equal(t, http.StatusNotFound, r.status, string(r.body))
	require.Equal(t, "IDENTITY_CHARACTER_NOT_FOUND", problem(t, r).Code)
	require.Equal(t, before, s.partyDetail(t, leader, pb.ID))
	status, _ := s.applicationStatus(t, pending.ID)
	require.Equal(t, "PENDING", status)
	require.Zero(t, s.outboxCount(t, "party.member_joined", pb.ID))
	require.Equal(t, 1, s.outboxCount(t, "parties.changed", pb.ID))
}
