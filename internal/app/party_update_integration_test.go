//go:build integration

// 用途：驗證隊伍設定修改的授權、密碼撤銷、待審處理與即時隊伍排他。
package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func (s identityServer) patchParty(t *testing.T, actor partyActor, id uuid.UUID, body string, want int) result {
	t.Helper()
	r, _ := s.send(t, http.MethodPatch, "/parties/"+id.String(), randomIP(), actor.token, body)
	require.Equal(t, want, r.status, string(r.body))
	return r
}

func TestPartyUpdate_PermissionAndFields(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SETLEAD1", 80)
	other := s.member(t, "SETMEMB1", 60)
	p := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"channel":"17"`)
	s.patchParty(t, other, p.ID, `{"title":"改名"}`, http.StatusForbidden)
	for _, body := range []string{`{}`, `{"title":null}`, `{"requires_password":true}`, `{"target_custom_name":"其他"}`, `{"scheduled_at":"2099-01-02T00:00:00Z"}`} {
		s.patchParty(t, leader, p.ID, body, http.StatusBadRequest)
	}
	r := s.patchParty(t, leader, p.ID, `{"target_raid_id":null,"target_custom_name":"地圖","channel":null,"note":"調整","title":"  集合  "}`, http.StatusOK)
	var got struct {
		partyBody
		Title            string
		Note             string
		RequiresApproval bool `json:"requires_approval"`
	}
	r.decode(t, &got)
	require.Equal(t, "集合", got.Title)
	require.Equal(t, "地圖", got.Target.Name)
	require.Equal(t, "調整", got.Note)
	require.True(t, got.RequiresApproval)
	require.Nil(t, got.Channel)
	require.Equal(t, int64(2), got.Revision)
	require.Equal(t, 1, s.outboxCount(t, "party.updated", p.ID))
}

func TestPartyUpdate_CredentialChanges(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SETLEAD2", 80)
	other := s.member(t, "SETMEMB2", 60)
	p := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"requires_password":true`, `"password":"old"`)
	path := "/parties/" + p.ID.String()
	grant, _ := s.send(t, http.MethodPost, path+"/password-checks", randomIP(), other.token, `{"password":"old"}`)
	require.Equal(t, http.StatusNoContent, grant.status)
	a, _ := s.apply(t, other, p.ID, `,"password":"old"`, http.StatusCreated)
	r := s.patchParty(t, leader, p.ID, `{"password":"newsecret"}`, http.StatusOK)
	require.NotContains(t, string(r.body), "newsecret")
	require.Equal(t, "newsecret", *s.partyDetail(t, leader, p.ID).Password)
	st, reason := s.applicationStatus(t, a.ID)
	require.Equal(t, "CANCELLED", st)
	require.Equal(t, "SETTINGS_CHANGED", *reason)
	require.Contains(t, s.notificationTypes(t, other), "party.application_auto_cancelled")
	denied, _ := s.send(t, http.MethodGet, path, randomIP(), other.token, "")
	require.Equal(t, http.StatusForbidden, denied.status)
	b, _ := s.apply(t, other, p.ID, `,"password":"newsecret"`, http.StatusCreated)
	s.patchParty(t, leader, p.ID, `{"requires_password":false}`, http.StatusOK)
	st, _ = s.applicationStatus(t, b.ID)
	require.Equal(t, "PENDING", st)
	s.patchParty(t, leader, p.ID, `{"requires_approval":false}`, http.StatusOK)
	st, _ = s.applicationStatus(t, b.ID)
	require.Equal(t, "CANCELLED", st)
	require.False(t, s.partyDetail(t, other, p.ID).Viewer.IsMember)
}

func TestPartyUpdate_LinkRequirement(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SETLEAD3", 80)
	other := s.member(t, "SETMEMB3", 60)
	linked := s.member(t, "SETLINK3", 60)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.auth_identities (id,account_id,provider,subject,created_at)
 SELECT $1,account_id,'DISCORD','linked',now() FROM identity.characters WHERE id=$2`, uuid.New(), linked.characterID)
	require.NoError(t, err)
	p := s.approvalParty(t, leader, s.firstRaidTargetID(t))
	a, _ := s.apply(t, other, p.ID, "", http.StatusCreated)
	b, _ := s.apply(t, linked, p.ID, "", http.StatusCreated)
	s.patchParty(t, leader, p.ID, `{"allow_unlinked":false}`, http.StatusOK)
	st, _ := s.applicationStatus(t, a.ID)
	require.Equal(t, "CANCELLED", st)
	st, _ = s.applicationStatus(t, b.ID)
	require.Equal(t, "PENDING", st)
}

func TestPartyUpdate_StartNow(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SETLEAD4", 80)
	other := s.member(t, "SETMEMB4", 60)
	raid := s.firstRaidTargetID(t)
	future := `"scheduled_at":"` + s.clk.Now().Add(72*time.Hour).UTC().Format(time.RFC3339) + `"`
	scheduled := s.approvalParty(t, leader, raid, future)
	app, _ := s.apply(t, other, scheduled.ID, "", http.StatusCreated)
	s.review(t, leader, scheduled.ID, app.ID, "accept", http.StatusOK)
	live := s.approvalParty(t, s.member(t, "SETLIVE4", 80), raid)
	pending, _ := s.apply(t, other, live.ID, "", http.StatusCreated)
	another := s.approvalParty(t, leader, raid, future)
	r := s.patchParty(t, leader, scheduled.ID, `{"scheduled_at":null}`, http.StatusOK)
	var got struct {
		Timing      string
		ActiveUntil time.Time `json:"active_until"`
	}
	r.decode(t, &got)
	require.Equal(t, "IMMEDIATE", got.Timing)
	require.WithinDuration(t, s.clk.Now().Add(24*time.Hour), got.ActiveUntil, time.Microsecond)
	st, reason := s.applicationStatus(t, pending.ID)
	require.Equal(t, "CANCELLED", st)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	conflict := s.patchParty(t, leader, another.ID, `{"scheduled_at":null,"title":"衝突"}`, http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, conflict).Code)
	require.Equal(t, int64(1), s.partyDetail(t, leader, another.ID).Revision)
}

func TestPartyUpdate_StartRejectsChangedMembers(t *testing.T) {
	testStartChanges(t, false)
}

func TestPartyUpdate_StartRejectsChangedApplications(t *testing.T) {
	testStartChanges(t, true)
}

func testStartChanges(t *testing.T, changeApplications bool) {
	s := newIdentityServer(t)
	leader := s.member(t, "SETLEAD5", 80)
	other := s.member(t, "SETMEMB5", 60)
	future := `"scheduled_at":"` + s.clk.Now().Add(72*time.Hour).UTC().Format(time.RFC3339) + `"`
	p := s.approvalParty(t, leader, s.firstRaidTargetID(t), future)
	app, _ := s.apply(t, other, p.ID, "", http.StatusCreated)
	s.review(t, leader, p.ID, app.ID, "accept", http.StatusOK)
	live := s.approvalParty(t, s.member(t, "SETLIVE5", 80), s.firstRaidTargetID(t))
	var pending applicationBody
	if changeApplications {
		pending, _ = s.apply(t, other, live.ID, "", 201)
	}
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT 1 FROM party.parties WHERE id=$1 FOR UPDATE`, p.ID)
	require.NoError(t, err)
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPatch, "/parties/"+p.ID.String(), randomIP(), leader.token, `{"scheduled_at":null}`)
		done <- r
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
    AND pid<>pg_backend_pid() AND wait_event_type='Lock' AND query LIKE '%party.parties%')`).Scan(&waiting)
		return err == nil && waiting
	}, 10*time.Second, 50*time.Millisecond)
	if changeApplications {
		// 新申請要先鎖角色；取消既有申請只需鎖該隊伍，能在等待本隊鎖時提交。
		r, _ := s.send(t, http.MethodDelete, "/parties/"+live.ID.String()+"/applications/"+pending.ID.String(), randomIP(), other.token, "")
		require.Equal(t, 204, r.status, string(r.body))
	} else {
		// 模擬另一個交易先讓成員離隊，預約改即時的操作必須重讀名單。
		_, err = tx.Exec(ctx, `UPDATE party.party_members SET left_at=now(), leave_reason='LEFT' WHERE party_id=$1 AND character_id=$2`, p.ID, other.characterID)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-done:
		require.Equal(t, http.StatusConflict, r.status, string(r.body))
		require.Equal(t, "PARTY_CONCURRENT_CHANGE", problem(t, r).Code)
	case <-time.After(15 * time.Second):
		t.Fatal("隊伍鎖放開後仍未收到回應")
	}
	var timing string
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT timing FROM party.parties WHERE id=$1`, p.ID).Scan(&timing))
	require.Equal(t, "SCHEDULED", timing)
	if changeApplications {
		status, reason := s.applicationStatus(t, pending.ID)
		require.Equal(t, "CANCELLED", status)
		require.Equal(t, "APPLICANT", *reason)
		require.NotContains(t, s.notificationTypes(t, other), "party.application_auto_cancelled")
		var n int
		require.NoError(t, s.pool.QueryRow(ctx, "SELECT count(*) FROM party.party_members WHERE party_id=$1 AND exclusive", p.ID).Scan(&n))
		require.Zero(t, n)
		require.Zero(t, s.outboxCount(t, "party.updated", p.ID))
	}
}

func TestPartyDetailConsistentRevision(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SNAPLEAD", 80)
	pb := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"requires_password":true`, `"password":"private"`)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	// 暫停在讀取成員資格時，讓另一筆交易先提交新版本的席位。
	_, err = tx.Exec(ctx, "LOCK TABLE party.party_members IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodGet, "/parties/"+pb.ID.String(), randomIP(), leader.token, "")
		done <- r
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation='party.party_members'::regclass AND NOT granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))`).Scan(&waiting)
		return err == nil && waiting
	}, 4*time.Second, 20*time.Millisecond)
	_, err = tx.Exec(ctx, "UPDATE party.parties SET revision=revision+1 WHERE id=$1", pb.ID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, "DELETE FROM party.party_slots WHERE party_id=$1 AND slot_order=2", pb.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	r := <-done
	require.Equal(t, 200, r.status, string(r.body))
	var before partyBody
	r.decode(t, &before)
	require.Equal(t, pb.Revision, before.Revision)
	require.Len(t, before.Slots, 2)
	after := s.partyDetail(t, leader, pb.ID)
	require.Equal(t, pb.Revision+1, after.Revision)
	require.Len(t, after.Slots, 1)
}

func TestPartyUpdate_RejectsUnrepresentableTime(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "DATELEAD", 80)
	raid := s.firstRaidTargetID(t)
	p := s.approvalParty(t, leader, raid, `"scheduled_at":"2099-01-02T00:00:00Z"`)
	s.patchParty(t, leader, p.ID, `{"scheduled_at":"9999-12-31T00:00:00Z"}`, 400)
	require.Equal(t, p.Revision, s.partyDetail(t, leader, p.ID).Revision)
	s.createParty(t, leader, createBody(leader.characterID, raid, `"scheduled_at":"9999-12-31T00:00:00Z"`), 400)
}
