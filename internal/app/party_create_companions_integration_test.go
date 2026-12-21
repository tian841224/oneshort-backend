//go:build integration

// 用途：建立隊伍時一併放入隊長其他角色的端到端整合測試：名單一次完成、整筆失敗不留殘餘、排他與並行。

package app_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// companionSlots 組出席位 JSON：第一席固定是隊長，其後每個元素是該席的角色 ID，空字串代表空位。
func companionSlots(seats ...string) string {
	parts := []string{`{}`}
	for _, id := range seats {
		if id == "" {
			parts = append(parts, `{}`)
			continue
		}
		parts = append(parts, fmt.Sprintf(`{"character_id":%q}`, id))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func (s identityServer) partyRowCounts(t *testing.T) (parties, members, listEvents int) {
	t.Helper()
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.parties`).Scan(&parties))
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_members`).Scan(&members))
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.outbox_events WHERE type = 'parties.changed'`).Scan(&listEvents))
	return parties, members, listEvents
}

func occupiedSlots(p partyBody) int {
	n := 0
	for _, sl := range p.Slots {
		if sl.Member != nil {
			n++
		}
	}
	return n
}

func TestPartyCreateCompanions_FirstReadAndPublishShowFullRoster(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CMPLEAD1", 80)
	alt := s.leaveAlt(t, leader, "CMPALT1")

	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		fmt.Sprintf(`"slots":%s`, companionSlots(alt.characterID.String(), "", "", "", ""))), http.StatusCreated)

	require.Equal(t, "RECRUITING", created.Status)
	require.Len(t, created.Slots, 6)
	require.Equal(t, 2, occupiedSlots(created), "第一次回應就是 2 / 6")
	require.Equal(t, "LEADER", created.Slots[0].Member.Role)
	require.Equal(t, "MEMBER", created.Slots[1].Member.Role)
	require.Equal(t, alt.characterID, created.Slots[1].Member.Character.ID)

	read := s.partyDetail(t, leader, created.ID)
	require.Equal(t, 2, occupiedSlots(read))
	require.True(t, read.Viewer.IsMember)

	parties, members, listEvents := s.partyRowCounts(t)
	require.Equal(t, 1, parties)
	require.Equal(t, 2, members, "同帳號兩個角色各一列成員")
	require.Equal(t, 1, listEvents, "首次發布只有一次列表失效，且 revision 為 1")
	var revision int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT (data->>'revision')::int FROM platform.outbox_events WHERE type = 'parties.changed'`).Scan(&revision))
	require.Equal(t, 1, revision)
	require.Zero(t, s.outboxCount(t, "party.member_joined", created.ID), "建隊時不發入隊事件")
}

func TestPartyCreateCompanions_SixSeatsFilledMakesPartyActive(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CMPLEAD2", 80)
	var ids []string
	for i := range 5 {
		ids = append(ids, s.leaveAlt(t, leader, fmt.Sprintf("CMPFULL%d", i)).characterID.String())
	}

	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		fmt.Sprintf(`"slots":%s`, companionSlots(ids...))), http.StatusCreated)

	require.Equal(t, "ACTIVE", created.Status)
	require.Equal(t, 6, occupiedSlots(created))
}

func TestPartyCreateCompanions_IgnoresSlotConditionsForOwnCharacters(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CMPLEAD3", 80)
	alt := s.leaveAlt(t, leader, "CMPALT3")

	slots := fmt.Sprintf(`[{},{"character_id":%q,"job_class_ids":[100],"min_level":150,"max_level":160,"is_required":true}]`, alt.characterID)
	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"slots":`+slots), http.StatusCreated)

	require.Equal(t, alt.characterID, created.Slots[1].Member.Character.ID)
}

func TestPartyCreateCompanions_RejectsWholeRequestWithoutResidue(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CMPLEAD4", 80)
	alt := s.leaveAlt(t, leader, "CMPALT4")
	stranger := s.member(t, "CMPSTRNG", 80)
	removed := s.leaveAlt(t, leader, "CMPGONE")
	del, _ := s.send(t, http.MethodDelete, "/me/characters/"+removed.characterID.String(), randomIP(), leader.token, "")
	require.Equal(t, http.StatusNoContent, del.status, string(del.body))

	for name, tc := range map[string]struct {
		slots string
		code  string
	}{
		"隊長席指定角色":    {fmt.Sprintf(`[{"character_id":%q},{}]`, alt.characterID), "PARTY_INVALID"},
		"同一角色佔兩席":    {companionSlots(alt.characterID.String(), alt.characterID.String()), "PARTY_INVALID"},
		"重複放入隊長":     {companionSlots(leader.characterID.String()), "PARTY_INVALID"},
		"空的角色 ID":    {companionSlots(uuid.Nil.String()), "PARTY_INVALID"},
		"別人的角色":      {companionSlots(stranger.characterID.String()), "IDENTITY_CHARACTER_NOT_FOUND"},
		"不存在的角色":     {companionSlots(uuid.NewString()), "IDENTITY_CHARACTER_NOT_FOUND"},
		"已停用的角色":     {companionSlots(removed.characterID.String()), "IDENTITY_CHARACTER_UNAVAILABLE"},
		"格式錯誤的角色 ID": {`[{},{"character_id":"abc"}]`, "REQUEST_VALIDATION_FAILED"},
		"席位超過六格":     {companionSlots(alt.characterID.String(), "", "", "", "", alt.characterID.String()), "PARTY_INVALID"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), leader.token, createBody(leader.characterID, raid, `"slots":`+tc.slots))
			require.GreaterOrEqual(t, r.status, 400, string(r.body))
			require.Less(t, r.status, 500, string(r.body))
			require.Equal(t, tc.code, problem(t, r).Code)
			parties, members, listEvents := s.partyRowCounts(t)
			require.Zero(t, parties)
			require.Zero(t, members)
			require.Zero(t, listEvents, "失敗的請求不能發出招募通知")
		})
	}
}

func TestPartyCreateCompanions_ActivityConflictLeavesNothingBehind(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "CMPPLAY1", 80)
	alt := s.leaveAlt(t, player, "CMPALT5")
	host := s.member(t, "CMPHOST1", 80)
	hosted, _ := s.createParty(t, host, createBody(host.characterID, raid, `"kind":"QUICK"`), http.StatusCreated)
	s.visitorCaseJoin(t, alt, hosted.ID, "", http.StatusNoContent)
	_, members, listEvents := s.partyRowCounts(t)

	r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), player.token, createBody(player.characterID, raid,
		fmt.Sprintf(`"slots":%s`, companionSlots(alt.characterID.String()))))
	require.Equal(t, http.StatusConflict, r.status, string(r.body))
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, r).Code)

	parties, afterMembers, afterEvents := s.partyRowCounts(t)
	require.Equal(t, 1, parties)
	require.Equal(t, members, afterMembers)
	require.Equal(t, listEvents, afterEvents)

	scheduled := s.clk.Now().Add(48 * time.Hour).Format(time.RFC3339)
	created, _ := s.createParty(t, player, createBody(player.characterID, raid,
		fmt.Sprintf(`"scheduled_at":%q`, scheduled), fmt.Sprintf(`"slots":%s`, companionSlots(alt.characterID.String()))), http.StatusCreated)
	require.Equal(t, 2, occupiedSlots(created), "預約隊伍不受即時隊伍排他限制")
}

func TestPartyCreateCompanions_ReplayedKeyCreatesOnePartyAndConcurrentCreatesTakeOne(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CMPLEAD6", 80)
	alt := s.leaveAlt(t, leader, "CMPALT6")
	body := createBody(leader.characterID, raid, fmt.Sprintf(`"slots":%s`, companionSlots(alt.characterID.String())))
	key := uuid.NewString()
	post := func(idem string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.srv.URL+"/api/v3/parties", strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", frontend)
		req.Header.Set("X-Forwarded-For", randomIP())
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		req.AddCookie(&http.Cookie{Name: "oneshort_session", Value: leader.token})
		resp, err := s.srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	require.Equal(t, http.StatusCreated, post(key))
	require.Equal(t, http.StatusCreated, post(key))
	parties, members, _ := s.partyRowCounts(t)
	require.Equal(t, 1, parties)
	require.Equal(t, 2, members)

	other := s.member(t, "CMPLEAD7", 80)
	otherAlt := s.leaveAlt(t, other, "CMPALT7")
	otherBody := createBody(other.characterID, raid, fmt.Sprintf(`"slots":%s`, companionSlots(otherAlt.characterID.String())))
	const n = 5
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), other.token, otherBody)
			statuses[i] = r.status
		}()
	}
	wg.Wait()
	created := 0
	for _, st := range statuses {
		switch st {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
		default:
			t.Fatalf("非預期的狀態碼 %d（全部：%v）", st, statuses)
		}
	}
	require.Equal(t, 1, created)
	parties, members, _ = s.partyRowCounts(t)
	require.Equal(t, 2, parties)
	require.Equal(t, 4, members, "失敗的並行請求不留下成員")
}

func TestPartyCreateCompanions_LocksCharactersInAscendingOrder(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	owner := s.member(t, "CMPORD1", 80)
	alt := s.leaveAlt(t, owner, "CMPORD2")
	// 讓同行角色的 ID 小於隊長，重現隊長先鎖、同行角色後鎖時與依 ID 升序取共享鎖的交易互相等待。
	small, large := owner.characterID, alt.characterID
	if bytes.Compare(small[:], large[:]) > 0 {
		small, large = large, small
	}
	body := createBody(large, raid, fmt.Sprintf(`"slots":%s`, companionSlots(small.String())))

	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	// 縮短死結偵測時間，發生循環等待時由這個交易收到 40P01，不會被建隊交易的重試掩蓋。
	_, err = tx.Exec(ctx, `SET LOCAL deadlock_timeout = '10ms'`)
	require.NoError(t, err)
	lockLarge, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(lockLarge) }()
	var smallPID, largePID int
	const share = `SELECT pg_backend_pid() FROM identity.characters WHERE id=$1 FOR SHARE`
	require.NoError(t, tx.QueryRow(ctx, share, small).Scan(&smallPID))
	require.NoError(t, lockLarge.QueryRow(ctx, share, large).Scan(&largePID))
	// 比較兩次等待的語句起始時間，確認整組角色由同一道 SQL 依序上鎖。
	waitingSince := func(blocker int) time.Time {
		t.Helper()
		var start time.Time
		require.Eventually(t, func() bool {
			return s.pool.QueryRow(ctx, `SELECT query_start FROM pg_stat_activity
				WHERE datname=current_database() AND wait_event_type='Lock'
				AND $1::int=ANY(pg_blocking_pids(pid)) AND query LIKE '%identity.characters%'`, blocker).Scan(&start) == nil
		}, 10*time.Second, 20*time.Millisecond)
		return start
	}

	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), owner.token, body)
		done <- r
	}()
	first := waitingSince(smallPID)

	_, err = tx.Exec(ctx, `SELECT 1 FROM identity.characters WHERE id=$1 FOR SHARE`, large)
	require.NoError(t, err, "建隊應依角色 ID 升序上鎖，不得與其他交易形成死結（SQLSTATE %s）", db.SQLState(err))
	require.NoError(t, tx.Commit(ctx))
	second := waitingSince(largePID)
	require.NoError(t, lockLarge.Commit(ctx))

	select {
	case r := <-done:
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
		require.True(t, first.Equal(second), "隊長與同行角色必須用同一道 SQL 鎖定")
		var created partyBody
		r.decode(t, &created)
		require.Equal(t, large, created.Slots[0].Member.Character.ID)
		require.Equal(t, small, created.Slots[1].Member.Character.ID)
	case <-time.After(15 * time.Second):
		t.Fatal("釋放角色鎖後未收到建隊回應")
	}
}
