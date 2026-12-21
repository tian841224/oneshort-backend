//go:build integration

// 用途：驗證隊伍設定修改的授權、密碼撤銷、待審處理與即時隊伍排他。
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

func TestPartyUpdate_PublicLeaderReplayRequiresOpenParty(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GWREPLAY", 80)
	party := s.approvalParty(t, leader, s.firstRaidTargetID(t))
	path := "/parties/" + party.ID.String()
	key := uuid.NewString()
	update := func() result {
		return sendIdem(t, s, http.MethodPatch, path, leader.token, key, `{"title":"隊長修改"}`)
	}
	first := update()
	require.Equal(t, http.StatusOK, first.status, string(first.body))
	replayed := update()
	require.Equal(t, http.StatusOK, replayed.status)
	require.Equal(t, "true", replayed.header.Get("Idempotent-Replayed"))
	require.Equal(t, first.body, replayed.body)
	require.Equal(t, party.Revision+1, s.partyDetail(t, leader, party.ID).Revision)
	s.disbandParty(t, leader, party.ID, http.StatusNoContent)
	closed := update()
	require.Equal(t, http.StatusNotFound, closed.status)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, closed).Code)
	require.Empty(t, closed.header.Get("Idempotent-Replayed"))
}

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
	raid := s.firstRaidTargetID(t)

	// 密碼房變更密碼：撤銷既有檢視授權且回應不回傳明文密碼。
	pwdParty, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"old"`), http.StatusCreated)
	pwdPath := "/parties/" + pwdParty.ID.String()
	grant, _ := s.send(t, http.MethodPost, pwdPath+"/password-checks", randomIP(), other.token, `{"password":"old"}`)
	require.Equal(t, http.StatusNoContent, grant.status)
	r := s.patchParty(t, leader, pwdParty.ID, `{"password":"newsecret"}`, http.StatusOK)
	require.NotContains(t, string(r.body), "newsecret")
	require.Equal(t, "newsecret", *s.partyDetail(t, leader, pwdParty.ID).Password)
	denied, _ := s.send(t, http.MethodGet, pwdPath, randomIP(), other.token, "")
	require.Equal(t, http.StatusForbidden, denied.status)

	// 審核房切密碼房與切開放房：皆以 SETTINGS_CHANGED 取消待審並通知。
	leader2 := s.member(t, "SETLD2B", 80)
	approvalParty := s.approvalParty(t, leader2, raid)
	a, _ := s.apply(t, other, approvalParty.ID, "", http.StatusCreated)
	s.patchParty(t, leader2, approvalParty.ID, `{"requires_approval":false,"requires_password":true,"password":"pass"}`, http.StatusOK)
	st, reason := s.applicationStatus(t, a.ID)
	require.Equal(t, "CANCELLED", st)
	require.Equal(t, "SETTINGS_CHANGED", *reason)
	require.Contains(t, s.notificationTypes(t, other), "party.application_auto_cancelled")

	s.patchParty(t, leader2, approvalParty.ID, `{"requires_password":false,"requires_approval":true}`, http.StatusOK)
	b, _ := s.apply(t, other, approvalParty.ID, "", http.StatusCreated)
	s.patchParty(t, leader2, approvalParty.ID, `{"requires_approval":false}`, http.StatusOK)
	st, _ = s.applicationStatus(t, b.ID)
	require.Equal(t, "CANCELLED", st)
	require.False(t, s.partyDetail(t, other, approvalParty.ID).Viewer.IsMember)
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

func TestPartyUpdate_TimeAfterAccountLock(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "TIMELDR", 80)
	scheduled := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"scheduled_at":"2099-01-01T00:00:00Z"`)
	patchWhileWaiting := func(t *testing.T, body string) result {
		t.Helper()
		return s.raceOnAccountLock(t, leader, func() result {
			r, _ := s.send(t, http.MethodPatch, "/parties/"+scheduled.ID.String(), randomIP(), leader.token, body)
			return r
		}, func() { s.clk.Advance(time.Second) })
	}

	t.Run("放開鎖時預約已過", func(t *testing.T) {
		// 送出時仍在「現在」的容許範圍內，取得鎖時已超過一分鐘。
		at := s.clk.Now().Add(-time.Minute + 500*time.Millisecond).Format(time.RFC3339Nano)
		r := patchWhileWaiting(t, fmt.Sprintf(`{"scheduled_at":%q}`, at))
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		p := problem(t, r)
		require.Equal(t, "PARTY_INVALID", p.Code)
		require.Len(t, p.Errors, 1)
		require.Equal(t, "scheduled_at", p.Errors[0].Field)
		require.Equal(t, scheduled, s.partyDetail(t, leader, scheduled.ID))
	})
	t.Run("放開鎖時剛好要轉即時", func(t *testing.T) {
		at := s.clk.Now().Add(time.Second).Format(time.RFC3339Nano)
		r := patchWhileWaiting(t, fmt.Sprintf(`{"scheduled_at":%q}`, at))
		require.Equal(t, http.StatusConflict, r.status, string(r.body))
		require.Equal(t, "PARTY_CONCURRENT_CHANGE", problem(t, r).Code)
		require.Equal(t, scheduled, s.partyDetail(t, leader, scheduled.ID))
	})
	t.Run("清空預約從取得鎖後算起", func(t *testing.T) {
		r := patchWhileWaiting(t, `{"scheduled_at":null}`)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var got struct {
			Timing      string
			ActiveUntil time.Time `json:"active_until"`
		}
		r.decode(t, &got)
		require.Equal(t, "IMMEDIATE", got.Timing)
		require.Equal(t, s.clk.Now().Add(24*time.Hour), got.ActiveUntil)
	})
}

func TestPartyUpdate_StartConcurrentWithApplicantJoiningElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name       string
		startFirst bool
	}{
		{"先轉即時", true},
		{"先加入其他隊伍", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			raid := s.firstRaidTargetID(t)
			leader := s.member(t, "SYNCLDR", 80)
			other := s.member(t, "SYNCOTHR", 80)
			player := s.member(t, "SYNCMAIN", 60)
			alt := s.leaveAlt(t, player, "SYNCALT")
			scheduled := s.approvalParty(t, leader, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
			live, _ := s.createParty(t, other, createBody(other.characterID, raid, `"kind":"QUICK"`), http.StatusCreated)
			app, _ := s.apply(t, player, scheduled.ID, "", http.StatusCreated)
			require.Equal(t, "PENDING", app.Status)

			start := func() result {
				r, _ := s.send(t, http.MethodPatch, "/parties/"+scheduled.ID.String(), randomIP(), leader.token, `{"scheduled_at":null}`)
				return r
			}
			join := func() result {
				r, _ := s.send(t, http.MethodPost, "/parties/"+live.ID.String()+"/members", randomIP(), alt.token, fmt.Sprintf(`{"character_id":%q}`, alt.characterID))
				return r
			}
			// 讓兩筆請求都完成預查，並依序等候同一個待審帳號的鎖。
			first, second := start, join
			if !tc.startFirst {
				first, second = join, start
			}
			done := make(chan result, 1)
			r1 := s.raceOnAccountLock(t, player, first, func() {
				go func() { done <- second() }()
				require.Eventually(t, func() bool {
					var waiting int
					err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
						WHERE datname = current_database() AND wait_event_type = 'Lock'
						  AND query LIKE '%identity.accounts%'`).Scan(&waiting)
					return err == nil && waiting == 2
				}, 3*time.Second, 20*time.Millisecond, "轉即時與加入另一隊都應鎖住待審者的帳號")
			})
			var r2 result
			select {
			case r2 = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("第二筆請求未在取得帳號鎖後完成")
			}
			started, joined := r1, r2
			if !tc.startFirst {
				started, joined = joined, started
			}
			require.Equal(t, http.StatusOK, started.status, string(started.body))
			if tc.startFirst {
				// 新的即時隊伍不在入隊前預查的取消清單，重送才可一併鎖定。
				require.Equal(t, http.StatusConflict, joined.status, string(joined.body))
				require.Equal(t, "PARTY_CONCURRENT_CHANGE", problem(t, joined).Code)
				joined = join()
			}
			require.Equal(t, http.StatusNoContent, joined.status, string(joined.body))
			require.True(t, s.partyDetail(t, player, live.ID).Viewer.IsMember)
			require.False(t, s.partyDetail(t, player, scheduled.ID).Viewer.HasPendingApplication)
			status, reason := s.applicationStatus(t, app.ID)
			require.Equal(t, "CANCELLED", status)
			require.NotNil(t, reason)
			require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
			require.Len(t, filter(s.notificationTypes(t, player), "party.application_auto_cancelled"), 1)
		})
	}
}

func TestPartyUpdate_StartCancelsBusyApplicantsOnly(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "NOWLEAD", 80)
	player := s.member(t, "NOWMAIN", 60)
	alt := s.leaveAlt(t, player, "NOWALT")
	free := s.member(t, "NOWFREE", 60)
	raid := s.firstRaidTargetID(t)
	future := s.approvalParty(t, leader, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	s.createParty(t, player, createBody(player.characterID, raid), 201)
	busyApp, _ := s.apply(t, alt, future.ID, "", 201)
	freeApp, _ := s.apply(t, free, future.ID, "", 201)
	require.Equal(t, "PENDING", busyApp.Status)
	s.patchParty(t, leader, future.ID, `{"scheduled_at":null}`, 200)
	status, reason := s.applicationStatus(t, busyApp.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	require.Len(t, filter(s.notificationTypes(t, player), "party.application_auto_cancelled"), 1)
	status, _ = s.applicationStatus(t, freeApp.ID)
	require.Equal(t, "PENDING", status)
}

func TestPartyUpdate_StartRejectsChangedApplications(t *testing.T) {
	testStartChanges(t, true)
}

func testStartChanges(t *testing.T, changeApplications bool) {
	s := newIdentityServer(t)
	leader := s.member(t, "SETLEAD5", 80)
	other := s.member(t, "SETMEMB5", 60)
	// 將較小的帳號 ID 指派給隊長，讓修改預約的交易在取得申請人帳號鎖之前就停住。
	var leaderFirst bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT a.account_id < b.account_id
		FROM identity.characters a, identity.characters b WHERE a.id=$1 AND b.id=$2`,
		leader.characterID, other.characterID).Scan(&leaderFirst))
	if !leaderFirst {
		leader, other = other, leader
	}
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
	r := s.raceOnAccountLock(t, leader, func() result {
		response, _ := s.send(t, http.MethodPatch, "/parties/"+p.ID.String(), randomIP(), leader.token, `{"scheduled_at":null}`)
		return response
	}, func() {
		if changeApplications {
			cancelled, _ := s.send(t, http.MethodDelete, "/parties/"+live.ID.String()+"/applications/"+pending.ID.String(), randomIP(), other.token, "")
			require.Equal(t, 204, cancelled.status, string(cancelled.body))
			return
		}
		_, err := s.pool.Exec(ctx, `UPDATE party.party_members SET left_at=now(), leave_reason='LEFT' WHERE party_id=$1 AND character_id=$2`, p.ID, other.characterID)
		require.NoError(t, err)
	})
	require.Equal(t, http.StatusConflict, r.status, string(r.body))
	require.Equal(t, "PARTY_CONCURRENT_CHANGE", problem(t, r).Code)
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
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"requires_password":true`, `"password":"private"`), http.StatusCreated)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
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
