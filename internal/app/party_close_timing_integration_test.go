//go:build integration

// 用途：確認關團時間涵蓋所有在隊席位，過期訪客在名單保留期限後才會被清除。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPartyClose_ClockBehindLastSeat(t *testing.T) {
	for _, kind := range []string{"玩家", "手動佔位"} {
		t.Run(kind, func(t *testing.T) {
			s := newIdentityServer(t)
			lead := s.member(t, "SKEWLEAD", 80)
			player := s.member(t, "SKEWJOIN", 60)
			room, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
			s.clk.Advance(time.Second)
			s.apply(t, player, room.ID, "", 201)
			expected := 2
			if kind == "手動佔位" {
				s.clk.Advance(time.Second)
				s.editSlot(t, lead, http.MethodPatch, "/parties/"+room.ID.String()+"/slots/"+room.Slots[2].ID.String(), `{"placeholder_label":"預留"}`, 200)
				expected++
			}
			latest := s.clk.Now()
			s.clk.Advance(-time.Second)
			s.disbandParty(t, lead, room.ID, 204)
			var n int
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_members m
				JOIN party.parties p ON p.id=m.party_id
				WHERE p.id=$1 AND p.status='CLOSED' AND p.closed_at=$2 AND p.updated_at=$2
				  AND m.left_at=$2 AND m.leave_reason='PARTY_CLOSED'`, room.ID, latest).Scan(&n))
			require.Equal(t, expected, n)
		})
	}
}

func TestPartyClose_ClockBehindApplication(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "SKEWHOST", 80)
	player := s.member(t, "SKEWWAIT", 60)
	room := s.approvalParty(t, lead, s.firstRaidTargetID(t))
	s.clk.Advance(time.Second)
	pending, _ := s.apply(t, player, room.ID, "", 201)
	latest := s.clk.Now()
	s.clk.Advance(-time.Second)
	s.disbandParty(t, lead, room.ID, 204)
	var consistent bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT p.closed_at=$2 AND a.decided_at=p.closed_at
		AND a.status='CANCELLED' AND a.cancel_reason='PARTY_CLOSED'
		FROM party.party_applications a JOIN party.parties p ON p.id=a.party_id
		WHERE a.id=$1`, pending.ID, latest).Scan(&consistent))
	require.True(t, consistent)
}

func TestPartyClosed_GuestRetention(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	player := s.member(t, "KEEPVIEW", 60)
	room, _ := s.createParty(t, guest, createBody(guest.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	s.visitorCaseJoin(t, player, room.ID, "", 204)
	s.disbandParty(t, guest, room.ID, 204)
	s.logoutBeforeGuest(t, guest)
	check := func(want int) {
		t.Helper()
		n, err := s.container.Identity.PurgeExpiredGuests(t.Context())
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
	check(0)
	s.clk.Advance(72*time.Hour - time.Microsecond)
	check(0)
	detail := s.partyDetail(t, player, room.ID)
	require.Equal(t, "CLOSED", detail.Status)
	require.Len(t, detail.Slots, 2)
	require.NotNil(t, detail.Slots[0].Member)
	require.Equal(t, guest.characterID, detail.Slots[0].Member.Character.ID)
	require.NotNil(t, detail.Slots[1].Member)
	require.Equal(t, player.characterID, detail.Slots[1].Member.Character.ID)
	s.clk.Advance(time.Microsecond)
	check(0)
	r, _ := s.send(t, http.MethodGet, "/parties/"+room.ID.String(), randomIP(), player.token, "")
	require.Equal(t, http.StatusNotFound, r.status)
	s.clk.Advance(time.Microsecond)
	check(1)
	var exists bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM identity.characters WHERE id=$1)`, guest.characterID).Scan(&exists))
	require.False(t, exists)
	history := s.partyHistory(t, player, "")
	require.Len(t, history.Items, 1)
	require.Equal(t, 2, history.Items[0].MemberCount)
}

func TestPartyClosed_PastGuestStillHasOpenParty(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	lead := s.member(t, "KEEPOPEN", 80)
	room, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	s.visitorCaseJoin(t, guest, room.ID, "", 204)
	s.removePartyMember(t, room.ID, guest, "me?all=true", 204)
	s.logoutBeforeGuest(t, guest)
	s.clk.Advance(73 * time.Hour)
	n, err := s.container.Identity.PurgeExpiredGuests(t.Context())
	require.NoError(t, err)
	require.Zero(t, n)
	s.disbandParty(t, lead, room.ID, 204)
	s.clk.Advance(73 * time.Hour)
	n, err = s.container.Identity.PurgeExpiredGuests(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestPartyClosed_GuestPurgeRechecksParticipation(t *testing.T) {
	s := newIdentityServer(t)
	ctx := t.Context()
	raid := s.firstRaidTargetID(t)
	host := s.member(t, "PURGEVIS", 80)
	quick, _ := s.createParty(t, host, createBody(host.characterID, raid, `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	approval := s.approvalParty(t, s.member(t, "PURGEAPP", 80), raid, `"slots":[{},{}]`)
	var ids []uuid.UUID
	guests := make(map[uuid.UUID]partyActor)
	for range 3 {
		guest := s.guestActor(t)
		ids = append(ids, guest.characterID)
		guests[guest.characterID] = guest
	}
	var ordered []uuid.UUID
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT array_agg(id ORDER BY account_id)
		FROM identity.characters WHERE id=ANY($1::uuid[])`, ids).Scan(&ordered))
	require.Len(t, ordered, 3)
	visitor, applicant, last := guests[ordered[0]], guests[ordered[1]], ordered[2]
	s.enterQuick(t, visitor, quick.ID, "", 204)
	app, _ := s.apply(t, applicant, approval.ID, "", 201)
	require.Equal(t, "PENDING", app.Status)
	s.logoutBeforeGuest(t, visitor)
	s.logoutBeforeGuest(t, applicant)
	s.logoutBeforeGuest(t, guests[last])
	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "GUEST_EXPIRED", *reason)
	var visits int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM party.party_visitors WHERE party_id=$1`, quick.ID).Scan(&visits))
	require.Zero(t, visits)

	// 只看房、只申請都可以清除。依排程的帳號順序，在第一筆的連帶刪除暫停。
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM identity.characters
		WHERE id=$1 FOR UPDATE`, visitor.characterID).Scan(&blocker))
	type outcome struct {
		n   int
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		n, err := s.container.Identity.PurgeExpiredGuests(ctx)
		done <- outcome{n, err}
	}()
	s.waitForPartyQueryLock(t, blocker, "identity.accounts")
	// 名單已選出，第三位訪客的參與紀錄直到此時才提交。
	_, err = tx.Exec(ctx, `INSERT INTO party.party_members
		(id,party_id,character_id,role,exclusive,joined_at,left_at,leave_reason)
		VALUES (gen_random_uuid(),$1,$2,'MEMBER',true,$3,$3,'LEFT')`, quick.ID, last, s.clk.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	select {
	case result := <-done:
		require.NoError(t, result.err)
		require.Equal(t, 2, result.n)
	case <-time.After(6 * time.Second):
		t.Fatal("等待清除訪客逾時")
	}
	var kept []uuid.UUID
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT array_agg(id) FROM identity.characters
		WHERE id=ANY($1::uuid[])`, ids).Scan(&kept))
	require.Equal(t, []uuid.UUID{last}, kept)
	s.disbandParty(t, host, quick.ID, 204)
	s.clk.Advance(73 * time.Hour)
	n, err := s.container.Identity.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}
