//go:build integration

// 用途：驗證歷史資料只保留七天：已關閉隊伍、公會配對紀錄、封禁、排程紀錄與公會聊天的刪除與讀取邊界。

package app_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// at 回傳 2026 年 12 月某日某時（台北時間）。
func at(day, hour int) time.Time {
	return time.Date(2026, 12, day, hour, 0, 0, 0, gamecalendar.Location)
}

// retentionServer 把時鐘固定在 2026-12-20 10:00（台北時間），須在建立任何 session 之前呼叫。
func retentionServer(t *testing.T) identityServer {
	t.Helper()
	s := newIdentityServer(t)
	s.clk.Set(at(20, 10))
	return s
}

func retentionJob(t *testing.T, c *app.Container, name string) scheduler.Job {
	t.Helper()
	for _, j := range c.Jobs() {
		if j.Name == name {
			require.NotNil(t, j.Run, name)
			return j
		}
	}
	require.FailNow(t, "找不到排程工作", name)
	return scheduler.Job{}
}

func (s identityServer) runRetention(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, retentionJob(t, s.container, name).Run(t.Context(), s.clk.Now()))
}

func (s identityServer) retentionExec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := s.pool.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

func (s identityServer) retentionCount(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), sql, args...).Scan(&n))
	return n
}

// retentionParty 直接寫入一支隊伍與一個席位；closedAt 為 nil 代表招募中。
func retentionParty(t *testing.T, pool *db.Pool, id uuid.UUID, title string, closedAt *time.Time, guildID, runID *uuid.UUID) {
	t.Helper()
	created := at(1, 9)
	status, reason := "RECRUITING", (*string)(nil)
	if closedAt != nil {
		status, reason = "CLOSED", ptrTo("LEADER_CLOSED")
	}
	scope := "PUBLIC"
	if guildID != nil {
		scope = "GUILD"
	}
	_, err := pool.Exec(t.Context(), `INSERT INTO party.parties (id,kind,scope,timing,type,target_custom_name,title,note,requires_password,
			requires_approval,allow_unlinked,show_channel_on_card,status,close_reason,closed_at,last_activity_at,active_until,revision,
			created_at,updated_at,guild_id,generated_by_match_run_id)
		VALUES ($1,'STANDARD',$2,'IMMEDIATE','BOSS','目標',$3,'',false,false,true,false,$4,$5,$6,$7,$7,1,$7,$7,$8,$9)`,
		id, scope, title, status, reason, closedAt, created, guildID, runID)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `INSERT INTO party.party_slots (id,party_id,slot_order,job_class_ids,is_required,is_open,note)
		VALUES (gen_random_uuid(),$1,1,'{}',false,true,'')`, id)
	require.NoError(t, err)
}

func ptrTo[T any](v T) *T { return &v }

// retentionMember 寫入一筆已離隊的成員列（離隊原因由呼叫端指定）。
func retentionMember(t *testing.T, pool *db.Pool, partyID, characterID uuid.UUID, joined, left time.Time, reason string) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `INSERT INTO party.party_members (id,party_id,character_id,role,exclusive,joined_at,left_at,leave_reason)
		VALUES (gen_random_uuid(),$1,$2,'MEMBER',false,$3,$4,$5)`, partyID, characterID, joined, left, reason)
	require.NoError(t, err)
}

func TestHistoryRetention_ClosedPartyCutoffAndCascade(t *testing.T) {
	s := retentionServer(t)
	player := s.member(t, "HRCASC", 60)
	old, fresh, open := uuid.New(), uuid.New(), uuid.New()
	retentionParty(t, s.pool, old, "十三日九點關閉", ptrTo(at(13, 9)), nil, nil)
	retentionParty(t, s.pool, fresh, "十三日十一點關閉", ptrTo(at(13, 11)), nil, nil)
	retentionParty(t, s.pool, open, "招募中", nil, nil, nil)
	for _, id := range []uuid.UUID{old, fresh} {
		retentionMember(t, s.pool, id, player.characterID, at(13, 8), at(13, 9), "PARTY_CLOSED")
	}
	s.retentionExec(t, `INSERT INTO party.party_visitors (party_id,character_id,password_verified,entered_at)
		VALUES ($1,$2,false,$3)`, old, player.characterID, at(13, 8))
	s.retentionExec(t, `INSERT INTO party.party_applications (id,party_id,character_id,status,cancel_reason,created_at,decided_at)
		VALUES (gen_random_uuid(),$1,$2,'CANCELLED','PARTY_CLOSED',$3,$3)`, old, player.characterID, at(13, 8))
	s.retentionExec(t, `INSERT INTO party.party_password_grants (party_id,account_id,granted_at,expires_at)
		SELECT $1, account_id, $2, $3 FROM identity.characters WHERE id=$4`, old, at(13, 8), at(14, 8), player.characterID)

	s.runRetention(t, "party.closed-retention")

	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, old))
	for _, table := range []string{"party_slots", "party_members", "party_visitors", "party_applications", "party_password_grants"} {
		require.Equal(t, 0, s.retentionCount(t, fmt.Sprintf(`SELECT count(*) FROM party.%s WHERE party_id=$1`, table), old), table)
	}
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, fresh))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.party_members WHERE party_id=$1`, fresh))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, open))
	// 重複執行結果相同。
	s.runRetention(t, "party.closed-retention")
	require.Equal(t, 2, s.retentionCount(t, `SELECT count(*) FROM party.parties`))
}

func TestHistoryRetention_OpenPartyKeepsLeftMembersAndKickLimit(t *testing.T) {
	s := retentionServer(t)
	leader := s.member(t, "HRKLDR", 80)
	player := s.member(t, "HRKICK", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	for _, day := range []int{1, 2, 3} {
		retentionMember(t, s.pool, room.ID, player.characterID, at(day, 8), at(day, 9), "KICKED")
	}
	_, r := s.apply(t, player, room.ID, "", http.StatusForbidden)
	require.Equal(t, "PARTY_KICK_LIMIT_REACHED", problem(t, r).Code)

	s.runRetention(t, "party.closed-retention")

	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, room.ID))
	require.Equal(t, 3, s.retentionCount(t, `SELECT count(*) FROM party.party_members WHERE party_id=$1 AND leave_reason='KICKED'`, room.ID))
	_, r = s.apply(t, player, room.ID, "", http.StatusForbidden)
	require.Equal(t, "PARTY_KICK_LIMIT_REACHED", problem(t, r).Code)
	require.Empty(t, s.partyHistory(t, player, "").Items, "十二月一至三日離隊的紀錄不顯示")
}

func TestHistoryRetention_PartyHistoryShowsOnlyLastSevenDays(t *testing.T) {
	s := retentionServer(t)
	player := s.member(t, "HRHIST", 60)
	shown, hidden := uuid.New(), uuid.New()
	retentionParty(t, s.pool, shown, "十四日離隊", nil, nil, nil)
	retentionParty(t, s.pool, hidden, "十二日離隊", nil, nil, nil)
	retentionMember(t, s.pool, shown, player.characterID, at(10, 8), at(14, 9), "LEFT")
	retentionMember(t, s.pool, hidden, player.characterID, at(10, 8), at(12, 9), "LEFT")

	page := s.partyHistory(t, player, "")

	require.Len(t, page.Items, 1)
	require.Equal(t, "十四日離隊", page.Items[0].Title)
	require.Equal(t, 1, page.Total)
}

// guildRetentionFixture 建立一個公會與其配對批次，供隊伍與配對紀錄刪除的測試共用。
type guildRetentionFixture struct {
	guildID uuid.UUID
	leader  partyActor
	path    string
}

func newGuildRetentionFixture(t *testing.T, s identityServer, code string) guildRetentionFixture {
	t.Helper()
	leader := s.member(t, code, 80)
	path := s.membershipGuild(t, leader, `{"name":"保留期公會","join_mode":"OPEN"}`)
	id, err := uuid.Parse(path[len("/guilds/"):])
	require.NoError(t, err)
	return guildRetentionFixture{guildID: id, leader: leader, path: path}
}

// run 寫入配對批次；cycle 為該週期的台北時間週一零點。
func (f guildRetentionFixture) run(t *testing.T, s identityServer, mode, status string, cycle, created time.Time, generated *time.Time, parties int) uuid.UUID {
	t.Helper()
	return f.runWithPlan(t, s, mode, status, cycle, created, generated,
		`{"parties":[`+strings.TrimSuffix(strings.Repeat(`{},`, parties), ",")+`]}`)
}

func (f guildRetentionFixture) runWithPlan(t *testing.T, s identityServer, mode, status string, cycle, created time.Time, generated *time.Time, plan string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	s.retentionExec(t, `INSERT INTO guild.guild_match_runs (id,guild_id,cycle_start,mode,status,plan,revision,created_at,generated_at)
		VALUES ($1,$2,$3,$4,$5,$6::jsonb,1,$7,$8)`, id, f.guildID, cycle, mode, status, plan, created, generated)
	return id
}

func (f guildRetentionFixture) link(t *testing.T, s identityServer, runID uuid.UUID, index int, title string, closedAt *time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	retentionParty(t, s.pool, id, title, closedAt, &f.guildID, &runID)
	s.retentionExec(t, `INSERT INTO guild.guild_match_run_parties (run_id,party_index,party_id) VALUES ($1,$2,$3)`, runID, index, id)
	return id
}

func TestHistoryRetention_GuildPartyDeletedWithLinkThenRun(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HRGPAR")
	generated := at(10, 9)
	run := f.run(t, s, "MANUAL", "GENERATED", at(14, 0), at(10, 9), &generated, 2)
	closedOld := f.link(t, s, run, 0, "十二日關閉", ptrTo(at(12, 9)))
	closedLater := f.link(t, s, run, 1, "十五日關閉", ptrTo(at(15, 9)))

	s.runRetention(t, "party.closed-retention")
	s.runRetention(t, "guild.match-run-retention")

	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, closedOld))
	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_run_parties WHERE party_id=$1`, closedOld))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, closedLater))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_run_parties WHERE party_id=$1`, closedLater))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`, run), "仍有隊伍指向時不刪配對紀錄")

	// 十二月十五日 09:00 關閉的隊伍已滿七天，但配對紀錄要等隊伍清理刪除隊伍與對照之後才會被刪。
	s.clk.Set(at(23, 10))
	s.runRetention(t, "guild.match-run-retention")
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`, run), "隊伍尚未刪除，配對紀錄仍保留")
	s.runRetention(t, "party.closed-retention")
	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE guild_id=$1`, f.guildID))
	s.runRetention(t, "guild.match-run-retention")
	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`, run))
}

func TestHistoryRetention_GeneratedRunLivesUntilItsLastPartyIsDeleted(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HRLAST")
	generated := at(1, 9)
	run := f.run(t, s, "MANUAL", "GENERATED", at(7, 0), at(1, 9), &generated, 2)
	f.link(t, s, run, 0, "十二月八日關閉", ptrTo(at(8, 9)))
	remaining := f.link(t, s, run, 1, "十二月十五日關閉", ptrTo(at(15, 9)))

	s.runRetention(t, "party.closed-retention")
	s.runRetention(t, "guild.match-run-retention")

	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_run_parties WHERE run_id=$1`, run))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`, run))
	r := s.membershipRequest(t, f.leader, http.MethodGet, f.path+"/match-runs", "", http.StatusOK)
	var list struct {
		Items []struct {
			ID      uuid.UUID `json:"id"`
			Parties []struct {
				PartyID uuid.UUID `json:"party_id"`
			} `json:"parties"`
		} `json:"items"`
	}
	r.decode(t, &list)
	require.Len(t, list.Items, 1)
	require.Equal(t, run, list.Items[0].ID)
	require.Len(t, list.Items[0].Parties, 1)
	require.Equal(t, remaining, list.Items[0].Parties[0].PartyID)

	// 十二月二十二日 10:00，最後一支隊伍關團已滿七天。
	s.clk.Set(at(22, 10))
	s.runRetention(t, "party.closed-retention")
	s.runRetention(t, "guild.match-run-retention")
	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`, run))
}

func TestHistoryRetention_GeneratedRunWithOpenPartiesIsKeptWhateverItsAge(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HROPEN")
	generated := at(1, 9)
	run := f.run(t, s, "MANUAL", "GENERATED", at(7, 0), at(1, 9), &generated, 1)
	f.link(t, s, run, 0, "招募中", nil)

	s.runRetention(t, "party.closed-retention")
	s.runRetention(t, "guild.match-run-retention")

	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`, run))
}

func TestHistoryRetention_DraftAndCancelledRunsFollowCycleEnd(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HRCYCLE")
	nov30 := time.Date(2026, 11, 30, 0, 0, 0, 0, gamecalendar.Location)
	created := at(1, 9)
	keptDrafts := map[string]uuid.UUID{
		"週期十二月十四日（尚未結束）":  f.run(t, s, "MANUAL", "DRAFT", at(14, 0), created, nil, 1),
		"週期十二月七日（結束未滿七天）": f.run(t, s, "MANUAL", "DRAFT", at(7, 0), created, nil, 1),
	}
	expiredDraft := f.run(t, s, "MANUAL", "DRAFT", nov30, created, nil, 1)
	expiredCancelled := f.run(t, s, "MANUAL", "CANCELLED", nov30, created, nil, 0)
	keptCancelled := f.run(t, s, "MANUAL", "CANCELLED", at(7, 0), created, nil, 0)
	scheduledMarker := f.run(t, s, "SCHEDULED", "CANCELLED", at(14, 0), created, nil, 0)

	s.runRetention(t, "guild.match-run-retention")

	exists := `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`
	require.Equal(t, 0, s.retentionCount(t, exists, expiredDraft), "週期十一月三十日的草案")
	require.Equal(t, 0, s.retentionCount(t, exists, expiredCancelled), "週期十一月三十日的取消紀錄")
	require.Equal(t, 1, s.retentionCount(t, exists, keptCancelled), "週期十二月七日的取消紀錄")
	require.Equal(t, 1, s.retentionCount(t, exists, scheduledMarker), "本週期的排程標記")
	for name, id := range keptDrafts {
		require.Equal(t, 1, s.retentionCount(t, exists, id), name)
	}
}

func TestHistoryRetention_MatchRunListToleratesDeletedParties(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HRLIST")
	oldAt := at(1, 9)
	bossA, bossB := uuid.New(), uuid.New()
	plan := fmt.Sprintf(`{"parties":[{"BossID":%q,"TimeSlot":2},{"BossID":%q,"TimeSlot":5}]}`, bossA, bossB)
	old := f.runWithPlan(t, s, "MANUAL", "GENERATED", at(7, 0), at(1, 8), &oldAt, plan)
	kept := f.link(t, s, old, 1, "仍在", nil)

	r := s.membershipRequest(t, f.leader, http.MethodGet, f.path+"/match-runs", "", http.StatusOK)
	var list struct {
		Items []struct {
			ID      uuid.UUID `json:"id"`
			Parties []struct {
				PartyID     uuid.UUID `json:"party_id"`
				BossID      uuid.UUID `json:"boss_id"`
				ScheduledAt time.Time `json:"scheduled_at"`
			} `json:"parties"`
		} `json:"items"`
	}
	r.decode(t, &list)

	require.Len(t, list.Items, 1)
	require.Equal(t, old, list.Items[0].ID)
	require.Len(t, list.Items[0].Parties, 1)
	require.Equal(t, kept, list.Items[0].Parties[0].PartyID)
	// 留下的是計畫第二支隊伍（位置 1）：Boss 與開始時間（週期起點加 5 個半小時時段）必須取自它。
	require.Equal(t, bossB, list.Items[0].Parties[0].BossID)
	require.True(t, at(7, 0).Add(150*time.Minute).Equal(list.Items[0].Parties[0].ScheduledAt))
}

func TestHistoryRetention_BanBoundaries(t *testing.T) {
	s := retentionServer(t)
	insert := func(subject string, created time.Time, until, lifted *time.Time) {
		t.Helper()
		s.retentionExec(t, `INSERT INTO identity.bans (id,provider,subject,created_at,banned_until,lifted_at)
			VALUES (gen_random_uuid(),'DISCORD',$1,$2,$3,$4)`, subject, created, until, lifted)
	}
	insert("lifted-old", at(1, 9), nil, ptrTo(at(10, 9)))
	insert("lifted-recent", at(1, 9), nil, ptrTo(at(14, 9)))
	insert("permanent", at(1, 9), nil, nil)
	insert("until-future", at(1, 9), ptrTo(at(25, 9)), nil)
	insert("until-old", at(1, 9), ptrTo(at(12, 9)), nil)
	insert("until-old-lifted-recent", at(1, 9), ptrTo(at(12, 9)), ptrTo(at(14, 9)))

	s.runRetention(t, "identity.ban-retention")

	rows, err := s.pool.Query(t.Context(), `SELECT subject FROM identity.bans ORDER BY subject`)
	require.NoError(t, err)
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var subject string
		require.NoError(t, rows.Scan(&subject))
		kept = append(kept, subject)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"lifted-recent", "permanent", "until-future", "until-old-lifted-recent"}, kept)
}

func TestHistoryRetention_AdminBanListHidesRoundsEndedOverSevenDaysAgo(t *testing.T) {
	s := retentionServer(t)
	insert := func(subject string, until, lifted *time.Time) {
		t.Helper()
		s.retentionExec(t, `INSERT INTO identity.bans (id,provider,subject,created_at,banned_until,lifted_at)
			VALUES (gen_random_uuid(),'DISCORD',$1,$2,$3,$4)`, subject, at(1, 9), until, lifted)
	}
	insert("1001", nil, ptrTo(at(10, 9)))
	insert("1002", nil, ptrTo(at(14, 9)))
	insert("1003", nil, nil)
	insert("1004", ptrTo(at(25, 9)), nil)
	insert("1005", ptrTo(at(12, 9)), nil)

	list, err := s.container.Identity.ListBans(t.Context(), s.pool, identity.BanFilter{}, page.Request[identity.BanCursor]{Limit: 10})
	require.NoError(t, err)

	var shown []string
	for _, ban := range list.Items {
		shown = append(shown, ban.DiscordID)
	}
	require.ElementsMatch(t, []string{"1002", "1003", "1004"}, shown)
}

func TestHistoryRetention_JobRunBoundaries(t *testing.T) {
	s := retentionServer(t)
	insert := func(job string, scheduled time.Time, status string, finished *time.Time) {
		t.Helper()
		s.retentionExec(t, `INSERT INTO platform.job_runs (job,scheduled_for,started_at,finished_at,status)
			VALUES ($1,$2,$2,$3,$4)`, job, scheduled, finished, status)
	}
	insert("test.running", at(1, 4), "RUNNING", nil)
	insert("test.succeeded", at(12, 4), "SUCCEEDED", ptrTo(at(12, 5)))
	insert("test.failed", at(14, 4), "FAILED", ptrTo(at(14, 5)))
	insert("test.partial", at(13, 4), "PARTIAL", ptrTo(at(13, 9)))

	s.runRetention(t, "platform.job-runs-retention")

	rows, err := s.pool.Query(t.Context(), `SELECT job FROM platform.job_runs ORDER BY job`)
	require.NoError(t, err)
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var job string
		require.NoError(t, rows.Scan(&job))
		kept = append(kept, job)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"test.failed", "test.running"}, kept)
}

func TestHistoryRetention_JobRunsDeletedInSeveralBatches(t *testing.T) {
	s := retentionServer(t)
	s.retentionExec(t, `INSERT INTO platform.job_runs (job,scheduled_for,started_at,finished_at,status)
		SELECT 'test.bulk', $1::timestamptz + n * interval '1 minute', $1, $1 + interval '1 second', 'SUCCEEDED'
		FROM generate_series(1, 1201) AS n`, at(1, 0))
	s.runRetention(t, "platform.job-runs-retention")
	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM platform.job_runs WHERE job='test.bulk'`))
}

func TestHistoryRetention_GuildChatReadAndPurge(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HRCHAT")
	insert := func(body string, created time.Time) {
		t.Helper()
		s.retentionExec(t, `INSERT INTO messaging.chat_messages
			(channel_type, channel_id, sender_character_id, client_msg_id, body_html, body_html_sha256, created_at)
			VALUES ('GUILD', $1, $2, gen_random_uuid(), $3, sha256(convert_to($3,'UTF8')), $4)`,
			f.guildID, f.leader.characterID, body, created)
	}
	insert("<p>十三日</p>", at(13, 9))
	insert("<p>十四日</p>", at(14, 9))

	page := s.guildMessages(t, f.leader, f.path, "")
	require.Len(t, page.Items, 1)
	require.Equal(t, "<p>十四日</p>", page.Items[0].BodyHTML)
	require.Equal(t, 2, s.retentionCount(t, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, f.guildID))

	s.runRetention(t, "messaging.chat-retention")

	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1`, f.guildID))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1 AND created_at=$2`, f.guildID, at(14, 9)))
}

func TestHistoryRetention_DemoPartiesReseededAfterDeletion(t *testing.T) {
	s := newDemoServer(t)
	s.clk.Set(at(1, 10))
	seed := func() int64 {
		t.Helper()
		parties, err := party.PrepareDemoParties(s.clk)
		require.NoError(t, err)
		seeder := identity.NewSeeder(identity.SeederDeps{Tx: s.container.Tx, Clock: s.clk, PINPepper: testPINPepper, Parties: parties})
		counts, err := seeder.SeedDemo(t.Context(), identity.DefaultDemoAccounts())
		require.NoError(t, err)
		return counts.Parties
	}
	require.EqualValues(t, 2, seed())
	s.retentionExec(t, `UPDATE party.parties SET status='CLOSED', close_reason='LEADER_CLOSED', closed_at=$1, hidden_reason=NULL, idle_stage=NULL`, at(10, 9))
	s.clk.Set(at(20, 10))

	s.runRetention(t, "party.closed-retention")

	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM party.parties`))
	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM party.demo_parties`))
	require.EqualValues(t, 2, seed())
	require.Equal(t, 2, s.retentionCount(t, `SELECT count(*) FROM party.demo_parties`))
	require.Equal(t, 2, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE status='RECRUITING'`))
}

func TestHistoryRetention_LockedPartySkippedAndBatchesOfOneHundred(t *testing.T) {
	s := retentionServer(t)
	s.retentionExec(t, `INSERT INTO party.parties (id,kind,scope,timing,type,target_custom_name,title,note,requires_password,
			requires_approval,allow_unlinked,show_channel_on_card,status,close_reason,closed_at,last_activity_at,active_until,revision,created_at,updated_at)
		SELECT ('00000000-0000-4000-8000-' || lpad(n::text,12,'0'))::uuid,'STANDARD','PUBLIC','IMMEDIATE','BOSS','目標',n::text,'',
			false,false,true,false,'CLOSED','LEADER_CLOSED',$1::timestamptz + n * interval '1 second',$2,$2,1,$2,$2
		FROM generate_series(1, 205) AS n`, at(10, 9), at(1, 9))
	// 以交易編號記錄每批實際刪除的隊伍數，確認一批一個交易。
	s.retentionExec(t, `CREATE TABLE party.cleanup_log (batch xid8 NOT NULL);
		CREATE FUNCTION party.audit_batch() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO party.cleanup_log VALUES (pg_current_xact_id()); RETURN OLD; END $$;
		CREATE TRIGGER audit_batch AFTER DELETE ON party.parties FOR EACH ROW EXECUTE FUNCTION party.audit_batch()`)
	lock, err := s.pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(lock) }()
	var locked string
	require.NoError(t, lock.QueryRow(t.Context(), `SELECT title FROM party.parties WHERE title='7' FOR UPDATE`).Scan(&locked))

	s.runRetention(t, "party.closed-retention")

	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties`))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE title='7'`))
	var batches []int64
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT array_agg(n ORDER BY n DESC) FROM (SELECT count(*) AS n FROM party.cleanup_log GROUP BY batch) AS counts`).Scan(&batches))
	require.Equal(t, []int64{100, 100, 4}, batches)

	require.NoError(t, testkit.Rollback(lock))
	s.runRetention(t, "party.closed-retention")
	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM party.parties`))
}

func TestHistoryRetention_PartialFailureAndCancellation(t *testing.T) {
	s := retentionServer(t)
	s.retentionExec(t, `INSERT INTO party.parties (id,kind,scope,timing,type,target_custom_name,title,note,requires_password,
			requires_approval,allow_unlinked,show_channel_on_card,status,close_reason,closed_at,last_activity_at,active_until,revision,created_at,updated_at)
		SELECT gen_random_uuid(),'STANDARD','PUBLIC','IMMEDIATE','BOSS','目標',CASE WHEN n = 101 THEN 'poison' ELSE n::text END,'',
			false,false,true,false,'CLOSED','LEADER_CLOSED',$1::timestamptz + n * interval '1 second',$2,$2,1,$2,$2
		FROM generate_series(1, 101) AS n`, at(10, 9), at(1, 9))
	s.retentionExec(t, `CREATE FUNCTION party.reject_poison() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF OLD.title = 'poison' THEN RAISE EXCEPTION 'poison'; END IF; RETURN OLD; END $$;
		CREATE TRIGGER reject_poison BEFORE DELETE ON party.parties FOR EACH ROW EXECUTE FUNCTION party.reject_poison()`)
	job := retentionJob(t, s.container, "party.closed-retention")

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, job.Run(cancelled, s.clk.Now()), context.Canceled)
	require.Equal(t, 101, s.retentionCount(t, `SELECT count(*) FROM party.parties`))

	err := job.Run(t.Context(), s.clk.Now())
	require.Error(t, err)
	require.True(t, errors.Is(err, scheduler.ErrPartial), "第一批已刪除、第二批失敗，應回報部分失敗: %v", err)
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties`))
}

// failSecondBatch 讓指定資料表的第二條刪除語句失敗：第一條語句提交後留下記號，之後的刪除一律拒絕。
func (s identityServer) failSecondBatch(t *testing.T, schema, table string) {
	t.Helper()
	s.retentionExec(t, fmt.Sprintf(`CREATE TABLE %[1]s.%[2]s_gate (n integer);
		CREATE FUNCTION %[1]s.%[2]s_gate_check() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF EXISTS (SELECT 1 FROM %[1]s.%[2]s_gate) THEN RAISE EXCEPTION 'second batch'; END IF; RETURN NULL; END $$;
		CREATE FUNCTION %[1]s.%[2]s_gate_mark() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO %[1]s.%[2]s_gate VALUES (1); RETURN NULL; END $$;
		CREATE TRIGGER gate_check BEFORE DELETE ON %[1]s.%[2]s FOR EACH STATEMENT EXECUTE FUNCTION %[1]s.%[2]s_gate_check();
		CREATE TRIGGER gate_mark AFTER DELETE ON %[1]s.%[2]s FOR EACH STATEMENT EXECUTE FUNCTION %[1]s.%[2]s_gate_mark()`, schema, table))
}

func TestHistoryRetention_BanAndJobRunPartialFailure(t *testing.T) {
	s := retentionServer(t)
	s.retentionExec(t, `INSERT INTO identity.bans (id,provider,subject,created_at,lifted_at)
		SELECT gen_random_uuid(),'DISCORD',n::text,$1,$2 FROM generate_series(1, 501) AS n`, at(1, 9), at(2, 9))
	s.retentionExec(t, `INSERT INTO platform.job_runs (job,scheduled_for,started_at,finished_at,status)
		SELECT 'test.bulk', $1::timestamptz + n * interval '1 minute', $1, $1 + interval '1 second', 'SUCCEEDED'
		FROM generate_series(1, 501) AS n`, at(1, 0))
	s.failSecondBatch(t, "identity", "bans")
	s.failSecondBatch(t, "platform", "job_runs")

	for name, table := range map[string]string{"identity.ban-retention": "identity.bans", "platform.job-runs-retention": "platform.job_runs"} {
		err := retentionJob(t, s.container, name).Run(t.Context(), s.clk.Now())
		require.Error(t, err, name)
		require.True(t, errors.Is(err, scheduler.ErrPartial), "%s：第一批已刪除、第二批失敗，應回報部分失敗: %v", name, err)
		require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM `+table), name)
	}
}

func TestHistoryRetention_MatchRunPartialFailureAndCancellation(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HRRPART")
	// 十一月三十日的週期在十二月七日結束，已滿七天；每筆草案用不同公會，避開同週期草案唯一限制。
	s.retentionExec(t, `INSERT INTO guild.guilds (id,name,join_mode,min_level,is_active,created_at,updated_at)
		SELECT gen_random_uuid(),'g'||n,'OPEN',0,true,$1,$1 FROM generate_series(1, 501) AS n`, at(1, 9))
	s.retentionExec(t, `INSERT INTO guild.guild_match_runs (id,guild_id,cycle_start,mode,status,plan,revision,created_at)
		SELECT gen_random_uuid(),g.id,$1,'MANUAL','DRAFT','{"parties":[{}]}'::jsonb,1,$2
		FROM guild.guilds AS g WHERE g.id <> $3 AND g.name LIKE 'g%' LIMIT 501`, time.Date(2026, 11, 30, 0, 0, 0, 0, gamecalendar.Location), at(1, 9), f.guildID)
	require.Equal(t, 501, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs`))
	job := retentionJob(t, s.container, "guild.match-run-retention")

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, job.Run(cancelled, s.clk.Now()), context.Canceled)
	require.Equal(t, 501, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs`))

	s.failSecondBatch(t, "guild", "guild_match_runs")
	err := job.Run(t.Context(), s.clk.Now())
	require.Error(t, err)
	require.True(t, errors.Is(err, scheduler.ErrPartial), "第一批已刪除、第二批失敗，應回報部分失敗: %v", err)
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs`))
}

func TestHistoryRetention_JobsAreRegisteredDaily(t *testing.T) {
	c := newContainer(t)
	for name, cron := range map[string]string{
		"party.closed-retention":      "45 4 * * *",
		"guild.match-run-retention":   "0 5 * * *",
		"identity.ban-retention":      "15 5 * * *",
		"platform.job-runs-retention": "30 5 * * *",
	} {
		job := retentionJob(t, c, name)
		require.Equal(t, cron, job.Cron, name)
		require.Equal(t, gamecalendar.Location, job.Location, name)
		require.Zero(t, job.Every, name)
		now := at(20, 10)
		require.True(t, job.CatchUp(now, now.Add(-24*time.Hour)), name)
		require.False(t, job.CatchUp(now, now.Add(-24*time.Hour-time.Second)), name)
	}
}

// 以下案例的截止時間是現在減 7 天（2026-12-13 10:00 台北時間）；剛好等於截止時間的列要刪除，晚一微秒的要保留。

func TestHistoryRetention_ExactCutoff_ClosedParty(t *testing.T) {
	s := retentionServer(t)
	cutoff := at(13, 10)
	exact, later := uuid.New(), uuid.New()
	retentionParty(t, s.pool, exact, "剛好滿七天", ptrTo(cutoff), nil, nil)
	retentionParty(t, s.pool, later, "晚一微秒", ptrTo(cutoff.Add(time.Microsecond)), nil, nil)

	s.runRetention(t, "party.closed-retention")

	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, exact))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1`, later))
}

func TestHistoryRetention_ExactCutoff_Bans(t *testing.T) {
	s := retentionServer(t)
	cutoff := at(13, 10)
	insert := func(subject string, until, lifted *time.Time) {
		t.Helper()
		s.retentionExec(t, `INSERT INTO identity.bans (id,provider,subject,created_at,banned_until,lifted_at)
			VALUES (gen_random_uuid(),'DISCORD',$1,$2,$3,$4)`, subject, at(1, 9), until, lifted)
	}
	insert("lifted-exact", nil, ptrTo(cutoff))
	insert("lifted-later", nil, ptrTo(cutoff.Add(time.Microsecond)))
	insert("until-exact", ptrTo(cutoff), nil)
	insert("until-later", ptrTo(cutoff.Add(time.Microsecond)), nil)

	s.runRetention(t, "identity.ban-retention")

	rows, err := s.pool.Query(t.Context(), `SELECT subject FROM identity.bans ORDER BY subject`)
	require.NoError(t, err)
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var subject string
		require.NoError(t, rows.Scan(&subject))
		kept = append(kept, subject)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"lifted-later", "until-later"}, kept)
}

func TestHistoryRetention_ExactCutoff_JobRuns(t *testing.T) {
	s := retentionServer(t)
	cutoff := at(13, 10)
	insert := func(job string, finished time.Time) {
		t.Helper()
		s.retentionExec(t, `INSERT INTO platform.job_runs (job,scheduled_for,started_at,finished_at,status)
			VALUES ($1,$2,$2,$3,'SUCCEEDED')`, job, at(1, 4), finished)
	}
	insert("test.exact", cutoff)
	insert("test.later", cutoff.Add(time.Microsecond))

	s.runRetention(t, "platform.job-runs-retention")

	require.Equal(t, 0, s.retentionCount(t, `SELECT count(*) FROM platform.job_runs WHERE job='test.exact'`))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM platform.job_runs WHERE job='test.later'`))
}

// 週期十二月七日的結束是十二月十四日 00:00；現在是十二月二十一日 00:00 時，結束剛好滿七天。
func TestHistoryRetention_ExactCutoff_DraftAndCancelledCycleEnd(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HREXACT")
	draft := f.run(t, s, "MANUAL", "DRAFT", at(7, 0), at(1, 9), nil, 1)
	cancelled := f.run(t, s, "MANUAL", "CANCELLED", at(7, 0), at(1, 9), nil, 0)
	exists := `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1`

	s.clk.Set(at(21, 0).Add(-time.Microsecond))
	s.runRetention(t, "guild.match-run-retention")
	require.Equal(t, 1, s.retentionCount(t, exists, draft), "週期結束晚一微秒才滿七天")
	require.Equal(t, 1, s.retentionCount(t, exists, cancelled))

	s.clk.Set(at(21, 0))
	s.runRetention(t, "guild.match-run-retention")
	require.Equal(t, 0, s.retentionCount(t, exists, draft), "週期結束剛好滿七天")
	require.Equal(t, 0, s.retentionCount(t, exists, cancelled))
}
