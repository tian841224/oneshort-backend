//go:build integration

// 用途：驗證排程紀錄與公會聊天只保留七天，已關閉隊伍、公會配對紀錄與封禁則永久保留。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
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

// runTimedJobs 以目前時鐘執行一次所有定時或固定間隔的工作，不含常駐工作。
func (s identityServer) runTimedJobs(t *testing.T) {
	t.Helper()
	for _, job := range s.container.Jobs() {
		if job.Cron != "" || job.Every > 0 {
			require.NoError(t, job.Run(t.Context(), s.clk.Now()), job.Name)
		}
	}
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

func TestHistoryRetention_KicksOlderThanSevenDaysStillCountButAreHidden(t *testing.T) {
	s := retentionServer(t)
	leader := s.member(t, "HRKLDR", 80)
	player := s.member(t, "HRKICK", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	for _, day := range []int{1, 2, 3} {
		retentionMember(t, s.pool, room.ID, player.characterID, at(day, 8), at(day, 9), "KICKED")
	}
	_, r := s.apply(t, player, room.ID, "", http.StatusForbidden)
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

// guildRetentionFixture 建立一個公會與其配對批次，供配對紀錄保留與查詢的測試共用。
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

// 依序執行全部定時工作，確認沒有任何一個會刪除這三類歷史資料。
func TestHistoryRetention_PartiesMatchRunsAndBansAreKept(t *testing.T) {
	s := retentionServer(t)
	f := newGuildRetentionFixture(t, s, "HRKEEP")
	generated := at(1, 9)
	run := f.run(t, s, "MANUAL", "GENERATED", at(7, 0), at(1, 9), &generated, 1)
	f.link(t, s, run, 0, "公會隊伍", ptrTo(at(2, 9)))
	retentionParty(t, s.pool, uuid.New(), "公開隊伍", ptrTo(at(2, 9)), nil, nil)
	lastMonth := time.Date(2026, 11, 2, 0, 0, 0, 0, gamecalendar.Location)
	f.run(t, s, "MANUAL", "DRAFT", lastMonth, lastMonth, nil, 1)
	f.run(t, s, "MANUAL", "CANCELLED", lastMonth, lastMonth, nil, 0)
	s.retentionExec(t, `INSERT INTO identity.bans (id,provider,subject,created_at,banned_until,lifted_at)
		VALUES (gen_random_uuid(),'DISCORD','expired',$1,$2,NULL), (gen_random_uuid(),'DISCORD','lifted',$1,NULL,$2)`, at(1, 9), at(2, 9))

	s.runTimedJobs(t)

	require.Equal(t, 2, s.retentionCount(t, `SELECT count(*) FROM party.parties`))
	require.Equal(t, 3, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_runs`))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM guild.guild_match_run_parties`))
	require.Equal(t, 2, s.retentionCount(t, `SELECT count(*) FROM identity.bans`))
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

func TestHistoryRetention_JobRunPartialFailure(t *testing.T) {
	s := retentionServer(t)
	s.retentionExec(t, `INSERT INTO platform.job_runs (job,scheduled_for,started_at,finished_at,status)
		SELECT 'test.bulk', $1::timestamptz + n * interval '1 minute', $1, $1 + interval '1 second', 'SUCCEEDED'
		FROM generate_series(1, 501) AS n`, at(1, 0))
	s.failSecondBatch(t, "platform", "job_runs")

	err := retentionJob(t, s.container, "platform.job-runs-retention").Run(t.Context(), s.clk.Now())
	require.ErrorIs(t, err, scheduler.ErrPartial, "第一批已刪除、第二批失敗，應回報部分失敗")
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM platform.job_runs`))
}

func TestHistoryRetention_JobRunsRetentionIsDaily(t *testing.T) {
	job := retentionJob(t, newContainer(t), "platform.job-runs-retention")
	require.Equal(t, "30 5 * * *", job.Cron)
	require.Equal(t, gamecalendar.Location, job.Location)
	require.Zero(t, job.Every)
	now := at(20, 10)
	require.True(t, job.CatchUp(now, now.Add(-24*time.Hour)))
	require.False(t, job.CatchUp(now, now.Add(-24*time.Hour-time.Second)))
}

// 以下案例的截止時間是現在減 7 天（2026-12-13 10:00 台北時間）；剛好等於截止時間的列要刪除，晚一微秒的要保留。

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
