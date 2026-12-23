//go:build integration

// 用途：驗證閒置狀態、成員活動與掃描期間的隊伍操作及提醒。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPartyLifecycle_LeaderHandoff(t *testing.T) {
	for _, reason := range []string{"IDLE", "MANUAL"} {
		t.Run(reason, func(t *testing.T) {
			s := newIdentityServer(t)
			raid := s.firstRaidTargetID(t)
			owner := s.quickLoginMember(t, "IDLORIG", 60)
			first, _ := s.createParty(t, owner, createBody(owner.characterID, raid), 201)
			s.logoutBeforeGuest(t, owner)
			guest := s.guestActor(t)
			room, _ := s.createParty(t, guest, createBody(guest.characterID, raid, `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
			next := s.member(t, "IDLNEXT", 80)
			s.visitorCaseJoin(t, next, room.ID, "", 204)
			stage := "WARNED"
			if reason == "MANUAL" {
				s.patchParty(t, guest, room.ID, `{"hidden":true}`, 200)
				stage = ""
			}
			// 訪客保持連線但沒有操作隊伍，隊伍閒置滿一小時時身分仍有效。
			for range 2 {
				s.clk.Advance(20 * time.Minute)
				me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest.token, "")
				require.Equal(t, http.StatusOK, me.status)
			}
			s.sweepAfter(t, 20*time.Minute)
			s.checkLifecycle(t, room.ID, "HIDDEN", reason, stage, s.clk.Now().Add(-time.Hour))
			s.clk.Advance(time.Minute)
			before := s.outboxCount(t, "parties.changed", room.ID)
			res, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"IDLORIG","pin":"1234"}`)
			s.checkGuestExitWithMemberSeat(t, res, owner, guest, first.ID, room.ID)
			after := s.partyDetail(t, next, room.ID)
			require.True(t, after.Viewer.IsManager)
			if reason == "MANUAL" {
				s.checkLifecycle(t, room.ID, "HIDDEN", "MANUAL", "", s.clk.Now())
				require.Equal(t, before, s.outboxCount(t, "parties.changed", room.ID))
				return
			}
			s.checkLifecycle(t, room.ID, "RECRUITING", "", "", s.clk.Now())
			require.Equal(t, before+1, s.outboxCount(t, "parties.changed", room.ID))
			require.Equal(t, "RECRUITING", s.partyDetail(t, partyActor{}, room.ID).Status)
		})
	}
}

func TestPartyLifecycle_ReplaceRoster(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "IDLGRID", 80)
	room, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
	s.sweepAfter(t, time.Hour)
	s.checkLifecycle(t, room.ID, "HIDDEN", "IDLE", "WARNED", s.clk.Now().Add(-time.Hour))
	s.clk.Advance(time.Minute)
	edit := editRoster(s.partyDetail(t, lead, room.ID))
	edit.Slots[0]["member_id"] = room.Slots[0].Member.MemberID
	edit.Slots[1]["placeholder_label"] = "保留"
	s.putRoster(t, lead, room.ID, edit, 200)
	s.checkLifecycle(t, room.ID, "ACTIVE", "", "", s.clk.Now())
	require.Equal(t, "ACTIVE", s.partyDetail(t, partyActor{}, room.ID).Status)
}

func TestPartyLifecycle_EditSlot(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "IDLSLOT", 80)
	room, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
	s.sweepAfter(t, 115*time.Minute)
	s.checkLifecycle(t, room.ID, "HIDDEN", "IDLE", "FINAL_WARNED", s.clk.Now().Add(-115*time.Minute))
	s.clk.Advance(time.Minute)
	s.editSlot(t, lead, http.MethodPatch, "/parties/"+room.ID.String()+"/slots/"+room.Slots[1].ID.String(), `{"placeholder_label":"預留"}`, 200)
	s.checkLifecycle(t, room.ID, "ACTIVE", "", "", s.clk.Now())
	require.Equal(t, "ACTIVE", s.partyDetail(t, partyActor{}, room.ID).Status)
}

func TestPartyLifecycle_MemberConfirmedAfterScan(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	first := s.member(t, "SCANONE", 80)
	next := s.member(t, "SCANNEXT", 80)
	player := s.member(t, "SCANJOIN", 60)
	blocked, _ := s.createParty(t, first, createBody(first.characterID, raid), 201)
	s.clk.Advance(time.Second)
	room, _ := s.createParty(t, next, createBody(next.characterID, raid), 201)
	s.apply(t, player, room.ID, "", 201)
	s.sweepAfter(t, 115*time.Minute)
	s.checkLifecycle(t, blocked.ID, "HIDDEN", "IDLE", "FINAL_WARNED", time.Time{})
	s.checkLifecycle(t, room.ID, "HIDDEN", "IDLE", "FINAL_WARNED", time.Time{})
	s.clk.Advance(5 * time.Minute)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	// 同一批已取回兩隊，讓掃描停在活動時間較早的第一隊，第二隊成員此時仍可確認。
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.party_members
    WHERE party_id=$1 AND character_id=$2 FOR SHARE`, blocked.ID, first.characterID).Scan(&blocker))
	job := s.lifecycleJob(t)
	done := make(chan error, 1)
	go func() { done <- job(ctx, s.clk.Now()) }()
	s.waitForPartyQueryLock(t, blocker, "party.party_members")
	s.confirmParty(t, player, room.ID, 204)
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(6 * time.Second):
		t.Fatal("等待閒置掃描逾時")
	}
	s.checkLifecycle(t, blocked.ID, "CLOSED", "", "", time.Time{})
	s.checkLifecycle(t, room.ID, "ACTIVE", "", "", s.clk.Now())
	require.Equal(t, 1, s.outboxCount(t, "party.closed", blocked.ID))
	require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
	require.Equal(t, 1, s.outboxCount(t, "party.idle_warning", room.ID))
	s.warningStages(t, room.ID, player, "FINAL_WARNED")
	s.warningStages(t, room.ID, next, "FINAL_WARNED")
}

func TestPartyLifecycle_NotificationDuringAction(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
	}{
		{"確認仍在", http.MethodPost, "/liveness"},
		{"隊長解散", http.MethodDelete, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			lead := s.member(t, "IDLRACE", 80)
			party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
			ctx := t.Context()
			p, err := s.container.Identity.Resolve(ctx, lead.token)
			require.NoError(t, err)
			tx, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()

			// 掃描先鎖住隊伍。隊長的操作此時已取得帳號鎖，正在等待同一支隊伍。
			var blocker int
			require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.parties WHERE id=$1 FOR UPDATE`, party.ID).Scan(&blocker))
			done := make(chan result, 1)
			go func() {
				r, _ := s.send(t, tc.method, "/parties/"+party.ID.String()+tc.path, randomIP(), lead.token, "")
				done <- r
			}()
			s.waitForPartyQueryLock(t, blocker, "party.parties")
			// 提醒的帳號外鍵必須能先完成檢查，掃描才能提交並交出隊伍鎖。
			_, err = tx.Exec(ctx, `SET LOCAL lock_timeout='500ms'`)
			require.NoError(t, err)
			_, noteErr := tx.Exec(ctx, `INSERT INTO messaging.notifications (id,account_id,type,data,created_at)
                VALUES (gen_random_uuid(),$1,'party.idle_warning','{}',$2)`, p.AccountID, s.clk.Now())
			if noteErr == nil {
				require.NoError(t, tx.Commit(ctx))
			} else {
				require.NoError(t, tx.Rollback(ctx))
			}
			select {
			case r := <-done:
				require.Equal(t, http.StatusNoContent, r.status, string(r.body))
			case <-time.After(6 * time.Second):
				t.Fatal("等待隊長操作逾時")
			}
			require.NoError(t, noteErr)
		})
	}
}
