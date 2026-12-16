//go:build integration

// 用途：驗證整隊編輯在等待隊伍鎖時遇到成員異動，以及原名單與同版本資料不符時的衝突處理。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPartyReplace_RosterChangesWhileWaitingForLock(t *testing.T) {
	for _, tc := range []struct {
		name      string
		leave     bool
		editIndex int
		wantCode  string
	}{
		{"目標格有人加入", false, 1, "PARTY_SLOT_CONFLICT"},
		{"其他格有人加入", false, 2, "PARTY_REVISION_CONFLICT"},
		{"目標格成員自行離隊", true, 1, "PARTY_REVISION_CONFLICT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "REPLCKH", 80)
			player := s.member(t, "REPLCKM", 60)
			pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
			if tc.leave {
				s.apply(t, player, pb.ID, "", 201)
			}
			before := s.partyDetail(t, leader, pb.ID)
			leaderNotes := s.notificationTypes(t, leader)
			playerNotes := s.notificationTypes(t, player)
			updates := s.outboxCount(t, "party.updated", pb.ID)
			edit := editRoster(before)
			edit.Slots[tc.editIndex]["note"] = "等待中的編輯"
			body := edit.body(t)

			// 讓 PUT 讀完在隊角色並取得角色鎖，直到等候隊伍鎖時才提交另一筆名單異動。
			ctx := t.Context()
			tx, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()
			_, err = tx.Exec(ctx, `SELECT 1 FROM party.parties WHERE id=$1 FOR UPDATE`, pb.ID)
			require.NoError(t, err)
			done := make(chan result, 1)
			go func() {
				r, _ := s.send(t, http.MethodPut, "/parties/"+pb.ID.String(), randomIP(), leader.token, body)
				done <- r
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				err := s.pool.QueryRow(ctx, `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
					AND pid<>pg_backend_pid() AND wait_event_type='Lock' AND query LIKE '%party.parties%'
				)`).Scan(&waiting)
				return err == nil && waiting
			}, 10*time.Second, 50*time.Millisecond)

			newID := uuid.New()
			if tc.leave {
				_, err = tx.Exec(ctx, `UPDATE party.party_members SET left_at=$3, leave_reason='LEFT'
					WHERE party_id=$1 AND character_id=$2 AND left_at IS NULL`, pb.ID, player.characterID, s.clk.Now())
			} else {
				_, err = tx.Exec(ctx, `INSERT INTO party.party_members
					(id, party_id, slot_id, character_id, role, exclusive, joined_at)
					VALUES ($1,$2,$3,$4,'MEMBER',true,$5)`, newID, pb.ID, before.Slots[1].ID, player.characterID, s.clk.Now())
			}
			require.NoError(t, err)
			_, err = tx.Exec(ctx, `UPDATE party.parties SET revision=revision+1 WHERE id=$1`, pb.ID)
			require.NoError(t, err)
			require.NoError(t, tx.Commit(ctx))

			select {
			case r := <-done:
				require.Equal(t, http.StatusConflict, r.status, string(r.body))
				require.Equal(t, tc.wantCode, problem(t, r).Code)
			case <-time.After(15 * time.Second):
				t.Fatal("釋放隊伍鎖後未收到整隊編輯回應")
			}
			after := s.partyDetail(t, leader, pb.ID)
			require.Equal(t, before.Revision+1, after.Revision)
			require.Len(t, after.Slots, 3)
			require.Equal(t, before.Slots[0], after.Slots[0])
			require.Equal(t, before.Slots[2], after.Slots[2])
			require.Equal(t, before.Slots[1].ID, after.Slots[1].ID)
			require.Empty(t, after.Slots[1].Note)
			if tc.leave {
				require.Nil(t, after.Slots[1].Member)
			} else {
				require.NotNil(t, after.Slots[1].Member)
				require.Equal(t, newID, after.Slots[1].Member.MemberID)
				require.Equal(t, player.characterID, after.Slots[1].Member.Character.ID)
			}
			require.Equal(t, leaderNotes, s.notificationTypes(t, leader))
			require.Equal(t, playerNotes, s.notificationTypes(t, player))
			require.Equal(t, updates, s.outboxCount(t, "party.updated", pb.ID))
			require.Zero(t, s.outboxCount(t, "party.member_left", pb.ID))
			require.Zero(t, s.partyRevocations(t, pb.ID, player))
		})
	}
}

func TestPartyReplace_SameRevisionDifferentOccupant(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPBASE", 80)
	player := s.member(t, "REPSEEN", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	s.apply(t, player, pb.ID, "", 201)
	before := s.partyDetail(t, leader, pb.ID)
	require.NotNil(t, before.Slots[1].Member)
	leaderNotes := s.notificationTypes(t, leader)
	playerNotes := s.notificationTypes(t, player)
	updates := s.outboxCount(t, "party.updated", pb.ID)
	edit := editRoster(before)
	edit.Base[1]["member_id"] = nil
	edit.Slots[2]["note"] = "其他格"
	r := s.putRoster(t, leader, pb.ID, edit, http.StatusConflict)
	require.Equal(t, "PARTY_REVISION_CONFLICT", problem(t, r).Code)
	edit.Slots[1]["note"] = "目標格"
	r = s.putRoster(t, leader, pb.ID, edit, http.StatusConflict)
	require.Equal(t, "PARTY_SLOT_CONFLICT", problem(t, r).Code)
	require.Equal(t, before, s.partyDetail(t, leader, pb.ID))
	require.Equal(t, leaderNotes, s.notificationTypes(t, leader))
	require.Equal(t, playerNotes, s.notificationTypes(t, player))
	require.Equal(t, updates, s.outboxCount(t, "party.updated", pb.ID))
	require.Zero(t, s.partyRevocations(t, pb.ID, player))
}

func TestPartyReplace_LoadJobsBeforeLocking(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPJOBS", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{},{},{},{}]`), 201)
	ctx := t.Context()
	var ids []int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT array_agg(id ORDER BY id) FROM catalog.job_classes`).Scan(&ids))
	require.Greater(t, len(ids), 1)
	edit := editRoster(pb)
	for _, slot := range edit.Slots {
		slot["job_class_ids"] = ids
	}
	body := edit.body(t)

	// 暫停職業清單的查詢，確認讀取參照資料時其他交易仍能取得隊伍鎖。
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, "LOCK TABLE catalog.job_classes IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPut, "/parties/"+pb.ID.String(), randomIP(), leader.token, body)
		done <- r
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE relation='catalog.job_classes'::regclass AND NOT granted
			AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))`).Scan(&waiting)
		return err == nil && waiting
	}, 4*time.Second, 20*time.Millisecond)
	var available bool
	require.NoError(t, tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM party.parties WHERE id=$1 FOR UPDATE SKIP LOCKED)`, pb.ID).Scan(&available))
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-done:
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var after partyBody
		r.decode(t, &after)
		require.Len(t, after.Slots, 6)
		for _, slot := range after.Slots {
			require.Equal(t, ids, slot.JobClassIDs)
		}
		require.True(t, available, "讀取職業清單時不應佔用隊伍鎖")
	case <-time.After(15 * time.Second):
		t.Fatal("釋放職業清單鎖後未收到整隊編輯回應")
	}
}
