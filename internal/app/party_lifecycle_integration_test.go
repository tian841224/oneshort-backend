//go:build integration

// 用途：以真實排程入口和可控時鐘驗證閒置提醒、活動與關閉的交易邊界。

package app_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func (s identityServer) lifecycleJob(t *testing.T) func(context.Context, time.Time) error {
	t.Helper()
	for _, job := range s.container.Jobs() {
		if job.Name == "party.lifecycle-sweep" {
			require.Equal(t, time.Minute, job.Every)
			return job.Run
		}
	}
	t.Fatal("找不到隊伍生命週期工作")
	return nil
}

func (s identityServer) sweepAfter(t *testing.T, d time.Duration) {
	t.Helper()
	s.clk.Advance(d)
	require.NoError(t, s.lifecycleJob(t)(t.Context(), s.clk.Now()))
}

func (s identityServer) warningStages(t *testing.T, id uuid.UUID, actor partyActor, want ...string) {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), `SELECT n.data->>'stage'
       FROM messaging.notifications n JOIN identity.characters c ON c.account_id=n.account_id
       WHERE c.id=$1 AND n.type='party.idle_warning' AND n.data->>'party_id'=$2
       ORDER BY n.created_at,n.id`, actor.characterID, id.String())
	require.NoError(t, err)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var stage string
		require.NoError(t, rows.Scan(&stage))
		got = append(got, stage)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, want, got)
}

func TestPartyLifecycle_Standard(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "IDLSTD", 80)
	member := s.member(t, "IDLJOIN", 60)
	alt := s.leaveAlt(t, member, "IDLALT")
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	id := party.ID
	s.apply(t, member, id, "", 201)
	s.apply(t, alt, id, "", 201)
	start := s.clk.Now()
	initialRevision := s.partyDetail(t, lead, id).Revision
	before := s.outboxCount(t, "parties.changed", id)
	s.sweepAfter(t, time.Hour-time.Second)
	s.checkLifecycle(t, id, "ACTIVE", "", "", start)
	s.sweepAfter(t, time.Second)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "WARNED", start)
	s.sweepAfter(t, 0)
	for _, a := range []partyActor{lead, member} {
		s.warningStages(t, id, a, "WARNED")
	}
	require.Equal(t, 1, s.outboxCount(t, "party.idle_warning", id))
	require.Equal(t, before+1, s.outboxCount(t, "parties.changed", id))
	s.patchParty(t, lead, id, `{"hidden":true,"title":"這次不應改名"}`, 409)
	s.sweepAfter(t, 55*time.Minute-time.Second)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "WARNED", start)
	s.sweepAfter(t, time.Second)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "FINAL_WARNED", start)
	s.sweepAfter(t, 5*time.Minute-time.Second)
	for _, a := range []partyActor{lead, member} {
		s.warningStages(t, id, a, "WARNED", "FINAL_WARNED")
	}
	require.Equal(t, 2, s.outboxCount(t, "party.idle_warning", id))
	rows, err := s.pool.Query(t.Context(), `SELECT room,data::text FROM platform.outbox_events
		WHERE type='party.idle_warning' ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	for i, stage := range []string{"WARNED", "FINAL_WARNED"} {
		require.True(t, rows.Next())
		var room, body string
		require.NoError(t, rows.Scan(&room, &body))
		require.Equal(t, "party:"+id.String(), room)
		require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"revision":%d,"stage":%q}`,
			id, initialRevision+int64(i)+1, stage), body)
	}
	require.False(t, rows.Next())
	require.NoError(t, rows.Err())
	require.Equal(t, initialRevision+2, s.partyDetail(t, member, id).Revision)
	require.Equal(t, before+1, s.outboxCount(t, "parties.changed", id))
	beforeConfirm := s.notificationTypes(t, member)
	s.confirmParty(t, member, id, 204)
	s.checkLifecycle(t, id, "ACTIVE", "", "", s.clk.Now())
	require.Equal(t, beforeConfirm, s.notificationTypes(t, member))
	require.Equal(t, before+2, s.outboxCount(t, "parties.changed", id))
	s.sweepAfter(t, time.Hour)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "WARNED", s.clk.Now().Add(-time.Hour))
	s.removePartyMember(t, id, member, "me?all=true", 204)
	s.checkLifecycle(t, id, "RECRUITING", "", "", s.clk.Now())
	s.sweepAfter(t, time.Hour)
	s.patchParty(t, lead, id, `{"title":"再出發"}`, 200)
	s.checkLifecycle(t, id, "RECRUITING", "", "", s.clk.Now())
}

func TestPartyLifecycle_QuickDelay(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "LATELDR", 80)
	member := s.member(t, "LATEMEM", 60)
	visitor := s.member(t, "LATEVIS", 60)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	id := party.ID
	s.visitorCaseJoin(t, member, id, "", 204)
	s.enterQuick(t, visitor, id, "", 204)
	start := s.clk.Now()
	s.sweepAfter(t, 4*time.Hour)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "FINAL_WARNED", start)
	s.confirmParty(t, member, id, 403)
	s.confirmParty(t, visitor, id, 404)
	require.Zero(t, s.outboxCount(t, "party.idle_warning", id))
	s.sweepAfter(t, 5*time.Minute-time.Second)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "FINAL_WARNED", start)
	s.warningStages(t, id, lead, "FINAL_WARNED")
	s.warningStages(t, id, member)
	s.warningStages(t, id, visitor)
	s.sweepAfter(t, time.Second)
	s.sweepAfter(t, 0)
	s.checkLifecycle(t, id, "CLOSED", "", "", time.Time{})
	require.Equal(t, 1, s.outboxCount(t, "party.closed", id))
	require.Contains(t, s.notificationTypes(t, lead), "party.closed")
	require.NotContains(t, s.notificationTypes(t, member), "party.closed")
	require.NotContains(t, s.notificationTypes(t, visitor), "party.closed")
	var reason string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT close_reason FROM party.parties WHERE id=$1`, id).Scan(&reason))
	require.Equal(t, "IDLE_TIMEOUT", reason)
	require.Equal(t, "PARTY_IDLE_ACTION_EXPIRED", problem(t, s.confirmParty(t, lead, id, 404)).Code)
	require.Equal(t, "PARTY_IDLE_ACTION_EXPIRED", problem(t, s.confirmParty(t, lead, uuid.New(), 404)).Code)
}

func TestPartyLifecycle_Chat(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "CHATLDR", 80)
	member := s.member(t, "CHATMEM", 60)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{},{}]`), 201)
	id := party.ID
	s.visitorCaseJoin(t, member, id, "", 204)
	speak := func() time.Time {
		t.Helper()
		ws := dialTestWS(t, s.srv, member.token)
		require.Equal(t, "ack", sendChat(t, ws, realtime.PartyChatRoom(id), uuid.NewString(), "在").Op)
		return s.clk.Now()
	}
	rev := s.partyDetail(t, lead, id).Revision
	s.clk.Advance(59 * time.Minute)
	last := speak()
	s.sweepAfter(t, time.Minute)
	s.checkLifecycle(t, id, "RECRUITING", "", "", last)
	require.Equal(t, rev, s.partyDetail(t, lead, id).Revision)
	s.sweepAfter(t, 59*time.Minute)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "WARNED", last)
	s.clk.Advance(time.Minute)
	last = speak()
	s.sweepAfter(t, time.Minute)
	s.checkLifecycle(t, id, "RECRUITING", "", "", last)
	s.patchParty(t, lead, id, `{"hidden":true}`, 200)
	s.clk.Advance(time.Minute)
	speak()
	s.sweepAfter(t, 3*time.Hour)
	s.checkLifecycle(t, id, "HIDDEN", "MANUAL", "", time.Time{})
	s.warningStages(t, id, lead, "WARNED")
}

func TestPartyLifecycle_ScheduledAndLocked(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "IDLSCHED", 80)
	raid := s.firstRaidTargetID(t)
	start := s.clk.Now()
	at := start.Add(2 * time.Hour)
	scheduled := s.approvalParty(t, lead, raid, fmt.Sprintf(`"scheduled_at":%q`, at.Format(time.RFC3339)))
	now := s.approvalParty(t, lead, raid, fmt.Sprintf(`"active_until":%q`, start.Add(5*time.Minute).Format(time.RFC3339)))
	s.sweepAfter(t, 30*time.Minute)
	s.checkLifecycle(t, now.ID, "RECRUITING", "", "", start)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, `SELECT id FROM party.parties WHERE id=$1 FOR UPDATE`, now.ID)
	require.NoError(t, err)
	s.clk.Advance(150*time.Minute - time.Second)
	bounded, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	require.NoError(t, s.lifecycleJob(t)(bounded, s.clk.Now()))
	s.checkLifecycle(t, scheduled.ID, "RECRUITING", "", "", start)
	s.sweepAfter(t, time.Second)
	s.checkLifecycle(t, scheduled.ID, "HIDDEN", "IDLE", "WARNED", start)
	s.checkLifecycle(t, now.ID, "RECRUITING", "", "", start)
	require.NoError(t, tx.Commit(ctx))
	s.sweepAfter(t, 0)
	s.checkLifecycle(t, now.ID, "HIDDEN", "IDLE", "FINAL_WARNED", start)
}

func TestPartyLifecycle_AcceptHidden(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "HIDAPPR", 80)
	first := s.member(t, "HIDACPT", 60)
	second := s.member(t, "HIDJOIN", 60)
	id := s.approvalParty(t, lead, s.firstRaidTargetID(t), `"slots":[{},{},{}]`).ID
	app, _ := s.apply(t, first, id, "", 201)
	next, _ := s.apply(t, second, id, "", 201)
	s.patchParty(t, lead, id, `{"hidden":true}`, 200)
	before := s.outboxCount(t, "parties.changed", id)
	s.review(t, lead, id, app.ID, "accept", http.StatusOK)
	s.checkLifecycle(t, id, "HIDDEN", "MANUAL", "", s.clk.Now())
	require.Equal(t, before, s.outboxCount(t, "parties.changed", id))
	s.patchParty(t, lead, id, `{"hidden":false}`, 200)
	s.sweepAfter(t, time.Hour)
	s.review(t, lead, id, next.ID, "accept", http.StatusOK)
	s.checkLifecycle(t, id, "ACTIVE", "", "", s.clk.Now())
	require.Equal(t, before+3, s.outboxCount(t, "parties.changed", id))
}

func TestPartyLifecycle_InFlightMessage(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "IDLSEND", 80)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
	id := party.ID
	s.sweepAfter(t, 115*time.Minute)
	s.checkLifecycle(t, id, "HIDDEN", "IDLE", "FINAL_WARNED", time.Time{})
	s.clk.Advance(5 * time.Minute)

	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.party_members
		WHERE party_id=$1 AND character_id=$2 FOR SHARE`, id, lead.characterID).Scan(&blocker))
	_, err = tx.Exec(ctx, `INSERT INTO messaging.chat_messages
		(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
		VALUES ('PARTY',$1,$2,gen_random_uuid(),'還在',$3)`, id, lead.characterID, s.clk.Now())
	require.NoError(t, err)
	sweep := s.lifecycleJob(t)
	done := make(chan error, 1)
	go func() { done <- sweep(ctx, s.clk.Now()) }()
	s.waitForPartyQueryLock(t, blocker, "party.party_members")
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(6 * time.Second):
		t.Fatal("等待閒置掃描逾時")
	}
	s.checkLifecycle(t, id, "RECRUITING", "", "", s.clk.Now())
	require.Len(t, s.partyMessages(t, lead, id), 1)
	require.Zero(t, s.outboxCount(t, "party.closed", id))
	s.sweepAfter(t, 115*time.Minute)
	s.sweepAfter(t, 5*time.Minute)
	s.checkLifecycle(t, id, "CLOSED", "", "", time.Time{})
	require.Contains(t, s.notificationTypes(t, lead), "party.closed")
	var n int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, id).Scan(&n))
	require.Zero(t, n)
}

func TestPartyLifecycle_InFlightVisitorMessage(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "IDLVHOST", 80)
	visitor := s.member(t, "IDLVSEE", 60)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
	id := party.ID
	s.enterQuick(t, visitor, id, "", http.StatusNoContent)
	s.clk.Advance(time.Hour)

	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	// 看房者的隊聊也算隊伍活動：發言已通過資格檢查但尚未提交時，掃描必須等它提交再判斷是否閒置。
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.party_visitors
		WHERE party_id=$1 AND character_id=$2 FOR SHARE`, id, visitor.characterID).Scan(&blocker))
	_, err = tx.Exec(ctx, `INSERT INTO messaging.chat_messages
		(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
		VALUES ('PARTY',$1,$2,gen_random_uuid(),'還在看',$3)`, id, visitor.characterID, s.clk.Now())
	require.NoError(t, err)
	sweep := s.lifecycleJob(t)
	done := make(chan error, 1)
	go func() { done <- sweep(ctx, s.clk.Now()) }()
	s.waitForPartyQueryLock(t, blocker, "party.party_visitors")
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(6 * time.Second):
		t.Fatal("等待閒置掃描逾時")
	}
	s.checkLifecycle(t, id, "RECRUITING", "", "", s.clk.Now())
	s.warningStages(t, id, lead)
}

func TestPartyLifecycle_MissingQuickLeader(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after time.Duration
	}{
		{"第一次提醒前", 0, time.Hour},
		{"最後提醒後", 115 * time.Minute, 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			lead := s.guestActor(t)
			player := s.member(t, "NOLDRMB", 70)
			party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
			s.visitorCaseJoin(t, player, party.ID, "", 204)
			s.sweepAfter(t, tc.before)
			_, err := s.pool.Exec(t.Context(), `DELETE FROM party.party_members WHERE party_id=$1 AND role='LEADER'`, party.ID)
			require.NoError(t, err)
			s.sweepAfter(t, tc.after)
			s.checkLifecycle(t, party.ID, "CLOSED", "", "", time.Time{})
			var reason string
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT close_reason FROM party.parties WHERE id=$1`, party.ID).Scan(&reason))
			require.Equal(t, "LEADER_EXPIRED", reason)
			s.warningStages(t, party.ID, player)
			require.Contains(t, s.notificationTypes(t, player), "party.closed")
		})
	}
}

func TestPartyLifecycle_AllFailed(t *testing.T) {
	s := newIdentityServer(t)
	ctx := t.Context()
	raid := s.firstRaidTargetID(t)
	for _, code := range []string{"FAILONE", "FAILTWO"} {
		lead := s.member(t, code, 80)
		s.createParty(t, lead, createBody(lead.characterID, raid), 201)
	}
	_, err := s.pool.Exec(ctx, `CREATE FUNCTION party.reject_warning() RETURNS trigger LANGUAGE plpgsql AS $$
  BEGIN RAISE EXCEPTION '拒絕提醒提交'; END $$;
  CREATE CONSTRAINT TRIGGER reject_warning AFTER UPDATE ON party.parties
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN (NEW.idle_stage='WARNED') EXECUTE FUNCTION party.reject_warning()`)
	require.NoError(t, err)
	s.clk.Advance(time.Hour)
	err = s.lifecycleJob(t)(ctx, s.clk.Now())
	require.Error(t, err)
	require.NotErrorIs(t, err, scheduler.ErrPartial)
	require.ErrorContains(t, err, "失敗 2 隊")
}

func TestPartyLifecycle_BatchesAndRetry(t *testing.T) {
	s := newIdentityServer(t)
	ctx := t.Context()
	lead := s.member(t, "PARTIAL", 80)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
	start := s.clk.Now()
	// 故意讓第一筆失敗，後面同一個活動時間仍超過一批，游標必須依隊伍 ID 接續掃描。
	s.clk.Advance(time.Second)
	_, err := s.pool.Exec(ctx, `WITH rooms AS (
		INSERT INTO party.parties (id,kind,scope,timing,scheduled_at,type,target_custom_name,title,note,
		    requires_password,requires_approval,allow_unlinked,show_channel_on_card,status,
		    last_activity_at,active_until,revision,created_at,updated_at)
		SELECT gen_random_uuid(),'STANDARD','PUBLIC','SCHEDULED',$1,'BOSS','測試','合團','',
		    false,true,true,false,'RECRUITING',$1,$2,1,$1,$1 FROM generate_series(1,202)
		RETURNING id
	), seats AS (
		INSERT INTO party.party_slots(id,party_id,slot_order,job_class_ids,is_required,is_open,note)
		SELECT gen_random_uuid(),id,1,'{}',false,true,'' FROM rooms RETURNING id,party_id
	)
	INSERT INTO party.party_members(id,party_id,slot_id,character_id,role,exclusive,joined_at)
	SELECT gen_random_uuid(),party_id,id,$3,'LEADER',false,$1 FROM seats`, s.clk.Now(), s.clk.Now().Add(time.Hour), lead.characterID)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `CREATE FUNCTION party.reject_warning() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '拒絕提醒提交'; END $$;
		CREATE CONSTRAINT TRIGGER reject_warning AFTER UPDATE ON party.parties
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
		WHEN (NEW.timing='IMMEDIATE' AND NEW.idle_stage='WARNED') EXECUTE FUNCTION party.reject_warning()`)
	require.NoError(t, err)
	s.clk.Advance(time.Hour)
	require.ErrorIs(t, s.lifecycleJob(t)(ctx, s.clk.Now()), scheduler.ErrPartial)
	s.checkLifecycle(t, party.ID, "RECRUITING", "", "", start)
	s.warningStages(t, party.ID, lead)
	require.Zero(t, s.outboxCount(t, "party.idle_warning", party.ID))
	require.Len(t, filter(s.notificationTypes(t, lead), "party.idle_warning"), 202)
	_, err = s.pool.Exec(ctx, `DROP TRIGGER reject_warning ON party.parties`)
	require.NoError(t, err)
	s.sweepAfter(t, 0)
	s.checkLifecycle(t, party.ID, "HIDDEN", "IDLE", "WARNED", start)
	s.warningStages(t, party.ID, lead, "WARNED")
	require.Len(t, filter(s.notificationTypes(t, lead), "party.idle_warning"), 203)
}

func TestPartyLifecycle_FinalWarningWaitsForStorage(t *testing.T) {
	s := newIdentityServer(t)
	lead := s.member(t, "SLOWWARN", 80)
	party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
	ctx := t.Context()
	start := s.clk.Now()
	s.clk.Advance(2 * time.Hour)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, `LOCK TABLE messaging.notifications IN SHARE MODE`)
	require.NoError(t, err)
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
	job := s.lifecycleJob(t)
	done := make(chan error, 1)
	go func() { done <- job(ctx, start) }()
	s.waitForPartyQueryLock(t, blocker, "messaging.notifications")
	// 寫入通知等待了兩分鐘。這段時間玩家尚未得到最後提醒。
	s.clk.Advance(2 * time.Minute)
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(6 * time.Second):
		t.Fatal("等待最後提醒逾時")
	}
	s.sweepAfter(t, 5*time.Minute-time.Second)
	s.checkLifecycle(t, party.ID, "HIDDEN", "IDLE", "FINAL_WARNED", start)
	s.sweepAfter(t, time.Second)
	s.checkLifecycle(t, party.ID, "CLOSED", "", "", time.Time{})
}
