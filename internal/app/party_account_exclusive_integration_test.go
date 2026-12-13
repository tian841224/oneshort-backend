//go:build integration

// 用途：從 HTTP 驗證同帳號多個角色的即時隊伍佔用、並發入隊與預約改即時。

package app_test

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPartyAccountExclusive_UntilLastCharacterLeaves(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "ACMAIN", 60)
	alt := s.leaveAlt(t, player, "ACALT")
	leader := s.member(t, "ACLEAD", 80)
	other := s.member(t, "ACOTHER", 80)
	first, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"slots":[{},{},{}]`), http.StatusCreated)
	second, _ := s.createParty(t, other, createBody(other.characterID, raid, `"kind":"QUICK"`), http.StatusCreated)
	s.apply(t, player, first.ID, "", http.StatusCreated)
	s.apply(t, alt, first.ID, "", http.StatusCreated)
	require.Equal(t, "ACTIVE", s.partyDetail(t, leader, first.ID).Status)

	s.removePartyMember(t, first.ID, player, "me?character_id="+player.characterID.String(), http.StatusNoContent)
	rejected := s.visitorCaseJoin(t, player, second.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, rejected).Code)
	require.Equal(t, second, s.partyDetail(t, other, second.ID))
	require.Zero(t, s.outboxCount(t, "party.member_joined", second.ID))

	s.removePartyMember(t, first.ID, alt, "me?character_id="+alt.characterID.String(), http.StatusNoContent)
	s.visitorCaseJoin(t, player, second.ID, "", http.StatusNoContent)
	require.True(t, s.partyDetail(t, player, second.ID).Viewer.IsMember)
}

func TestPartyAccountExclusive_ConcurrentAdmissions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		success  int
		conflict string
	}{
		{"快速加入", http.StatusNoContent, "PARTY_ACTIVITY_CONFLICT"},
		{"隊長接受", http.StatusOK, "PARTY_APPLICATION_NOT_PENDING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			raid := s.firstRaidTargetID(t)
			player := s.member(t, "ACRMAIN", 60)
			actors := []partyActor{player, s.leaveAlt(t, player, "ACRALT")}
			leaders := []partyActor{s.member(t, "ACRONE", 80), s.member(t, "ACRTWO", 80)}
			var parties [2]partyBody
			var apps [2]applicationBody
			approval := tc.success == http.StatusOK
			for i, leader := range leaders {
				if approval {
					parties[i] = s.approvalParty(t, leader, raid)
					apps[i], _ = s.apply(t, actors[i], parties[i].ID, "", http.StatusCreated)
					require.Equal(t, "PENDING", apps[i].Status)
				} else {
					parties[i], _ = s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`), http.StatusCreated)
				}
			}

			var wg sync.WaitGroup
			start := make(chan struct{})
			var results [2]result
			for i, actor := range actors {
				wg.Go(func() {
					<-start
					if approval {
						path := fmt.Sprintf("/parties/%s/applications/%s", parties[i].ID, apps[i].ID)
						results[i], _ = s.send(t, http.MethodPatch, path, randomIP(), leaders[i].token, `{"action":"accept"}`)
					} else {
						path := "/parties/" + parties[i].ID.String() + "/members"
						results[i], _ = s.send(t, http.MethodPost, path, randomIP(), actor.token, fmt.Sprintf(`{"character_id":%q}`, actor.characterID))
					}
				})
			}
			close(start)
			wg.Wait()

			require.ElementsMatch(t, []int{tc.success, http.StatusConflict}, []int{results[0].status, results[1].status})
			for i, r := range results {
				after := s.partyDetail(t, leaders[i], parties[i].ID)
				if r.status == tc.success {
					require.NotNil(t, after.Slots[1].Member)
					require.Equal(t, actors[i].characterID, after.Slots[1].Member.Character.ID)
					require.Equal(t, 1, s.outboxCount(t, "party.member_joined", after.ID))
					if approval {
						status, _ := s.applicationStatus(t, apps[i].ID)
						require.Equal(t, "ACCEPTED", status)
					}
				} else {
					require.Equal(t, tc.conflict, problem(t, r).Code)
					require.Nil(t, after.Slots[1].Member)
					require.Equal(t, parties[i].Revision, after.Revision)
					require.Zero(t, s.outboxCount(t, "party.member_joined", after.ID))
					if approval {
						status, reason := s.applicationStatus(t, apps[i].ID)
						require.Equal(t, "CANCELLED", status)
						require.NotNil(t, reason)
						require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
						require.Len(t, filter(s.notificationTypes(t, player), "party.application_auto_cancelled"), 1)
					}
				}
			}
		})
	}
}

func TestPartyAccountExclusive_LeaderSessionExpiresWhileWaiting(t *testing.T) {
	for _, start := range []bool{false, true} {
		t.Run(map[bool]string{false: "審核接受", true: "預約改即時"}[start], func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "EXPHEAD", 80)
			player := s.member(t, "EXPPLAY", 60)
			var extra []string
			if start {
				extra = []string{`"scheduled_at":"2099-01-01T00:00:00Z"`}
			}
			room := s.approvalParty(t, leader, s.firstRaidTargetID(t), extra...)
			app, _ := s.apply(t, player, room.ID, "", http.StatusCreated)
			require.Equal(t, "PENDING", app.Status)
			path := fmt.Sprintf("/parties/%s/applications/%s", room.ID, app.ID)
			body := `{"action":"accept"}`
			if start {
				path, body = "/parties/"+room.ID.String(), `{"scheduled_at":null}`
			}
			ctx := t.Context()
			p, err := s.container.Identity.Resolve(ctx, leader.token)
			require.NoError(t, err)
			tag, err := s.pool.Exec(ctx, `UPDATE identity.sessions SET expires_at=$1 WHERE id=$2`, s.clk.Now().Add(time.Second), p.SessionID)
			require.NoError(t, err)
			require.EqualValues(t, 1, tag.RowsAffected())
			before := s.partyDetail(t, player, room.ID)
			notes := s.notificationTypes(t, player)
			var events int
			require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&events))

			r := s.raceOnAccountLock(t, player, func() result {
				res, _ := s.send(t, http.MethodPatch, path, randomIP(), leader.token, body)
				return res
			}, func() { s.clk.Advance(time.Second) })

			require.Equal(t, http.StatusUnauthorized, r.status, string(r.body))
			require.Equal(t, "ACCESS_SESSION_REQUIRED", problem(t, r).Code)
			require.Equal(t, before, s.partyDetail(t, player, room.ID))
			state, reason := s.applicationStatus(t, app.ID)
			require.Equal(t, "PENDING", state)
			require.Nil(t, reason)
			require.Equal(t, notes, s.notificationTypes(t, player))
			var after int
			require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&after))
			require.Equal(t, events, after)
		})
	}
}

func TestPartyAccountExclusive_StartRejectsOtherCharacterInAnotherParty(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "ASMAIN", 60)
	alt := s.leaveAlt(t, player, "ASALT")
	leader := s.member(t, "ASLEAD", 80)
	active, _ := s.createParty(t, alt, createBody(alt.characterID, raid), http.StatusCreated)
	future := s.clk.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	scheduled, _ := s.createParty(t, leader, createBody(leader.characterID, raid, fmt.Sprintf(`"scheduled_at":%q`, future)), http.StatusCreated)
	app, _ := s.apply(t, player, scheduled.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", app.Status)
	other := s.approvalParty(t, s.member(t, "ASOTHER", 80), raid)
	pending, _ := s.apply(t, leader, other.ID, "", http.StatusCreated)
	require.Equal(t, "PENDING", pending.Status)
	path := "/parties/" + scheduled.ID.String()
	before, _ := s.send(t, http.MethodGet, path, randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, before.status)

	rejected := s.patchParty(t, leader, scheduled.ID, `{"scheduled_at":null,"title":"不可生效"}`, http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, rejected).Code)
	after, _ := s.send(t, http.MethodGet, path, randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, after.status)
	require.JSONEq(t, string(before.body), string(after.body))
	require.Equal(t, active, s.partyDetail(t, alt, active.ID))
	status, _ := s.applicationStatus(t, pending.ID)
	require.Equal(t, "PENDING", status)
	require.NotContains(t, s.notificationTypes(t, leader), "party.application_auto_cancelled")
}

func TestPartyAccountExclusive_StartCancelsOtherCharacterApplications(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "ASCLEAD", 80)
	player := s.member(t, "ASCMAIN", 60)
	alt := s.leaveAlt(t, player, "ASCALT")
	other := s.member(t, "ASCOTHER", 80)
	future := fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(72*time.Hour).UTC().Format(time.RFC3339))
	scheduled, _ := s.createParty(t, leader, createBody(leader.characterID, raid, future), http.StatusCreated)
	s.apply(t, player, scheduled.ID, "", http.StatusCreated)
	live := s.approvalParty(t, other, raid, `"kind":"QUICK"`)
	later := s.approvalParty(t, other, raid, future)
	pending, _ := s.apply(t, alt, live.ID, "", http.StatusCreated)
	keep, _ := s.apply(t, alt, later.ID, "", http.StatusCreated)
	require.Equal(t, "PENDING", pending.Status)

	s.patchParty(t, leader, scheduled.ID, `{"scheduled_at":null}`, http.StatusOK)
	status, reason := s.applicationStatus(t, pending.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	require.Len(t, filter(s.notificationTypes(t, player), "party.application_auto_cancelled"), 1)
	status, _ = s.applicationStatus(t, keep.ID)
	require.Equal(t, "PENDING", status)
}
