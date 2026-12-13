//go:build integration

// 用途：透過 HTTP 驗證看房、待審、入隊和被移出的資格變化。

package app_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestPartyVisitorTransitions_UnlinkedMayVisitButNotJoin(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VUHEAD", 80)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"allow_unlinked":false`), 201)
	players := []partyActor{s.member(t, "VUQUICK", 60), s.guestActor(t)}
	for _, player := range players {
		s.enterQuick(t, player, room.ID, "", 204)
		require.Equal(t, "PARTY_UNLINKED_NOT_ALLOWED", problem(t, s.visitorCaseJoin(t, player, room.ID, "", 403)).Code)
		require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	}
	s.patchParty(t, leader, room.ID, `{"requires_approval":true}`, 200)
	for _, player := range players {
		s.enterQuick(t, player, room.ID, "", 204)
		_, r := s.apply(t, player, room.ID, "", 403)
		require.Equal(t, "PARTY_UNLINKED_NOT_ALLOWED", problem(t, r).Code)
		require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	}
}

func TestPartyVisitorTransitions_ApplicationOutcomes(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VAHEAD", 80)
	player := s.member(t, "VAAPPLY", 60)
	alt := s.leaveAlt(t, player, "VAALT")
	other := s.member(t, "VAOTHER", 70)
	room := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"channel":"33"`)
	path := "/parties/" + room.ID.String()

	// 申請前沒進過房，自行取消仍取得看房資格。
	app, _ := s.apply(t, player, room.ID, "", 201)
	r, _ := s.send(t, http.MethodDelete, path+"/applications/"+app.ID.String(), randomIP(), player.token, "")
	require.Equal(t, 204, r.status, string(r.body))
	afterCancel := s.partyDetail(t, player, room.ID)
	require.True(t, afterCancel.Viewer.IsVisitor)
	require.False(t, afterCancel.Viewer.HasPendingApplication)
	require.Nil(t, afterCancel.Channel)

	// 主角色已進房，用分身送出申請後不能沿用主角色的舊看房紀錄。
	app, _ = s.apply(t, alt, room.ID, "", 201)
	pending := s.partyDetail(t, player, room.ID)
	require.True(t, pending.Viewer.HasPendingApplication)
	require.False(t, pending.Viewer.IsVisitor)
	s.review(t, leader, room.ID, app.ID, "reject", 200)
	afterReject := s.partyDetail(t, player, room.ID)
	require.False(t, afterReject.Viewer.IsVisitor)
	require.False(t, afterReject.Viewer.HasPendingApplication)

	s.enterQuick(t, player, room.ID, "", 204)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	s.apply(t, alt, room.ID, "", 201)
	s.patchParty(t, leader, room.ID, `{"requires_approval":false}`, 200)
	require.False(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
	s.patchParty(t, leader, room.ID, `{"requires_approval":true}`, 200)
	s.enterQuick(t, player, room.ID, "", 204)
	s.apply(t, alt, room.ID, "", 201)
	winner, _ := s.apply(t, other, room.ID, "", 201)
	s.review(t, leader, room.ID, winner.ID, "accept", 200)
	afterFull := s.partyDetail(t, player, room.ID)
	require.False(t, afterFull.Viewer.IsVisitor)
	require.False(t, afterFull.Viewer.HasPendingApplication)
	require.False(t, afterFull.Viewer.IsMember)
	s.enterQuick(t, player, room.ID, "", 204)
	require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
}

func TestPartyVisitorTransitions_LastPendingApplication(t *testing.T) {
	for _, outcome := range []string{"reject", "cancel"} {
		t.Run(outcome, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "VMHEAD", 80)
			player := s.member(t, "VMMAIN", 60)
			alt := s.leaveAlt(t, player, "VMALT")
			room := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"kind":"QUICK"`)
			first, _ := s.apply(t, player, room.ID, "", 201)
			last, _ := s.apply(t, alt, room.ID, "", 201)
			cancel := func(id uuid.UUID) {
				t.Helper()
				r, _ := s.send(t, http.MethodDelete, "/parties/"+room.ID.String()+"/applications/"+id.String(), randomIP(), player.token, "")
				require.Equal(t, 204, r.status, string(r.body))
			}

			cancel(first.ID)
			pending := s.partyDetail(t, player, room.ID).Viewer
			require.True(t, pending.HasPendingApplication)
			require.False(t, pending.IsVisitor)
			// 詳情會優先顯示待審，須另外確認沒有過早寫入看房紀錄。
			var visits int
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_visitors WHERE party_id=$1`, room.ID).Scan(&visits))
			require.Zero(t, visits)

			if outcome == "reject" {
				s.review(t, leader, room.ID, last.ID, "reject", 200)
			} else {
				cancel(last.ID)
			}
			viewer := s.partyDetail(t, player, room.ID).Viewer
			require.False(t, viewer.HasPendingApplication)
			require.Equal(t, outcome == "cancel", viewer.IsVisitor)
		})
	}
}

func TestPartyVisitorTransitions_RemovalRequiresReentry(t *testing.T) {
	for _, reason := range []string{"REMOVED_BY_EDIT", "KICKED"} {
		t.Run(reason, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "VRHEAD", 80)
			player := s.member(t, "VRMEMBER", 60)
			alt := s.leaveAlt(t, player, "VRALT")
			room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`), 201)
			s.enterQuick(t, player, room.ID, "", 204)
			s.visitorCaseJoin(t, player, room.ID, "", 204)
			s.enterQuick(t, alt, room.ID, "", 204)
			altVisiting := func() bool {
				t.Helper()
				var exists bool
				require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS (
					SELECT FROM party.party_visitors WHERE party_id=$1 AND character_id=$2
				)`, room.ID, alt.characterID).Scan(&exists))
				return exists
			}
			require.True(t, altVisiting())
			before := s.partyDetail(t, player, room.ID)
			require.True(t, before.Viewer.IsMember)
			require.False(t, before.Viewer.IsVisitor)
			require.NotNil(t, before.Slots[1].Member)
			memberID := before.Slots[1].Member.MemberID
			if reason == "REMOVED_BY_EDIT" {
				edit := editRoster(before)
				edit.Slots[1]["member_id"] = nil
				edit.Removed = []uuid.UUID{memberID}
				s.putRoster(t, leader, room.ID, edit, 200)
			} else {
				s.removePartyMember(t, room.ID, leader, memberID.String(), 204)
			}
			require.False(t, altVisiting())
			after := s.partyDetail(t, player, room.ID)
			require.False(t, after.Viewer.IsMember)
			require.False(t, after.Viewer.IsVisitor)
			s.enterQuick(t, player, room.ID, "", 204)
			require.True(t, s.partyDetail(t, player, room.ID).Viewer.IsVisitor)
		})
	}
}
