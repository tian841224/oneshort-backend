//go:build integration

// 用途：驗證公會一次建立或解散大量隊伍時，交易內的資料庫來回次數與隊伍數無關。

package party_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const batchPartyCount = 100

type guildBatchFixture struct {
	guild, run, boss uuid.UUID
	chars            []uuid.UUID
	plans            []party.GuildPartyPlan
	start            time.Time
}

// seedGuildBatch 建立一個公會、兩個成員帳號與六個角色，並備妥 batchPartyCount 支六人滿隊的配對名單。
func seedGuildBatch(t *testing.T, pool *db.Pool, now time.Time) guildBatchFixture {
	t.Helper()
	ctx := t.Context()
	f := guildBatchFixture{guild: uuid.New(), run: uuid.New(), boss: uuid.New(), start: time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)}
	owner, other := uuid.New(), uuid.New()
	for range 6 {
		f.chars = append(f.chars, uuid.New())
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO catalog.job_classes(id,name) VALUES (100,'戰士')`)
	exec(`INSERT INTO catalog.raid_targets(id,kind,name,sort_order) VALUES ($1,'BOSS','練習首領',1)`, f.boss)
	exec(`INSERT INTO identity.accounts(id,kind,created_at) VALUES ($1,'MEMBER',$3),($2,'MEMBER',$3)`, owner, other, now)
	for i, id := range f.chars {
		account := owner
		if i >= 3 {
			account = other
		}
		exec(`INSERT INTO identity.characters(id,account_id,name,player_code,job_class_id,level,is_primary,created_at,updated_at)
		    VALUES ($1,$2,$3,NULL,100,90,$4,$5,$5)`, id, account, "角色"+string(rune('A'+i)), i == 0 || i == 3, now)
	}
	exec(`INSERT INTO guild.guilds(id,name,join_mode,min_level,is_active,created_at,updated_at) VALUES ($1,'批次公會','OPEN',0,true,$2,$2)`, f.guild, now)
	exec(`INSERT INTO guild.guild_members(guild_id,account_id,role,joined_at) VALUES ($1,$2,'LEADER',$4),($1,$3,'OFFICER',$4)`, f.guild, owner, other, now)
	exec(`INSERT INTO guild.guild_match_runs(id,guild_id,cycle_start,mode,status,plan,revision,created_at)
	    VALUES ($1,$2,$3,'MANUAL','DRAFT',$5::jsonb,1,$4)`, f.run, f.guild, f.start, now, `{"parties":[`+strings.TrimSuffix(strings.Repeat("{},", batchPartyCount), ",")+`]}`)
	for i := range batchPartyCount {
		plan := party.GuildPartyPlan{
			RunID: f.run, BossID: f.boss, LeaderCharacterID: f.chars[0], Title: "練習首領", ScheduledAt: f.start.Add(time.Duration(i) * time.Minute),
			MinLevel: 70, AllowUnlinked: true,
		}
		for j, id := range f.chars {
			plan.Slots = append(plan.Slots, party.GuildPartySlot{CharacterID: id, JobClassIDs: []int16{100}, Required: j == 0})
		}
		f.plans = append(f.plans, plan)
	}
	return f
}

func TestCreateGuildParties_RoundTripsIndependentOfPartyCount(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	f := seedGuildBatch(t, pool, clk.Now())
	counting, counter := testkit.NewCountingPool(t, pool)
	runner := db.NewRunner(counting, db.Hooks{})
	m := newPartyTestModule(t, counting, runner, clk)

	var ids []uuid.UUID
	counter.Reset()
	err := runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		var err error
		ids, err = m.CreateGuildParties(ctx, tx, f.guild, clk.Now(), f.plans)
		return err
	})
	require.NoError(t, err)
	t.Logf("建立 %d 支六人隊伍的資料庫來回次數：%d", batchPartyCount, counter.Count())
	require.LessOrEqual(t, counter.Count(), 15, "交易內來回次數必須與隊伍數無關")

	require.Len(t, ids, batchPartyCount)
	var parties, slots, members, leaders, events int
	require.NoError(t, pool.QueryRow(ctx, `SELECT
	    (SELECT count(*) FROM party.parties WHERE guild_id=$1 AND generated_by_match_run_id=$2),
	    (SELECT count(*) FROM party.party_slots),
	    (SELECT count(*) FROM party.party_members WHERE left_at IS NULL),
	    (SELECT count(*) FROM party.party_members WHERE role='LEADER' AND character_id=$3),
	    (SELECT count(*) FROM platform.outbox_events WHERE type='parties.changed')`, f.guild, f.run, f.chars[0]).
		Scan(&parties, &slots, &members, &leaders, &events))
	require.Equal(t, []int{batchPartyCount, batchPartyCount * 6, batchPartyCount * 6, batchPartyCount, batchPartyCount},
		[]int{parties, slots, members, leaders, events})
	for i, id := range ids {
		var at time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT scheduled_at FROM party.parties WHERE id=$1`, id).Scan(&at))
		require.True(t, f.plans[i].ScheduledAt.Equal(at), "隊伍 ID 必須依名單順序回傳")
	}
}

func TestCloseGuildParties_RoundTripsIndependentOfPartyCount(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	f := seedGuildBatch(t, pool, clk.Now())
	setupRunner := db.NewRunner(pool, db.Hooks{})
	setup := newPartyTestModule(t, pool, setupRunner, clk)
	require.NoError(t, setupRunner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		_, err := setup.CreateGuildParties(ctx, tx, f.guild, clk.Now(), f.plans)
		return err
	}))

	counting, counter := testkit.NewCountingPool(t, pool)
	runner := db.NewRunner(counting, db.Hooks{})
	m := newPartyTestModule(t, counting, runner, clk)
	counter.Reset()
	require.NoError(t, runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return m.CloseGuildParties(ctx, tx, f.guild)
	}))
	t.Logf("解散含 %d 支六人隊伍的公會的資料庫來回次數：%d", batchPartyCount, counter.Count())
	require.LessOrEqual(t, counter.Count(), 20, "交易內來回次數必須與隊伍數無關")

	var closed, ended, notes, closedEvents int
	require.NoError(t, pool.QueryRow(ctx, `SELECT
	    (SELECT count(*) FROM party.parties WHERE status='CLOSED' AND close_reason='GUILD_DISBANDED'),
	    (SELECT count(*) FROM party.party_members WHERE leave_reason='PARTY_CLOSED' AND member_count_at_leave=6),
	    (SELECT count(*) FROM messaging.notifications),
	    (SELECT count(*) FROM platform.outbox_events WHERE type='party.closed')`).Scan(&closed, &ended, &notes, &closedEvents))
	require.Equal(t, []int{batchPartyCount, batchPartyCount * 6, batchPartyCount * 2, batchPartyCount}, []int{closed, ended, notes, closedEvents})
}

// 配對隊伍是預約隊，成員不佔活動排他；已在即時隊的角色仍可被排進公會配對。
func TestCreateGuildParties_IgnoresImmediatePartyOccupancy(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	m := newPartyTestModule(t, pool, runner, clk)
	f := seedGuildBatch(t, pool, clk.Now())
	now := clk.Now()
	quick, slot := uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO party.parties(id,kind,scope,timing,type,target_custom_name,title,note,requires_password,requires_approval,allow_unlinked,show_channel_on_card,status,last_activity_at,active_until,revision,created_at,updated_at)
	    VALUES ($1,'STANDARD','PUBLIC','IMMEDIATE','GROUP','自訂','即時隊','',false,false,true,false,'RECRUITING',$2,$2,1,$2,$2)`, quick, now)
	exec(`INSERT INTO party.party_slots(id,party_id,slot_order,job_class_ids,is_required,note,is_open) VALUES ($1,$2,1,'{}',false,'',true)`, slot, quick)
	exec(`INSERT INTO party.party_members(id,party_id,slot_id,character_id,role,exclusive,joined_at) VALUES ($1,$2,$3,$4,'LEADER',true,$5)`, uuid.New(), quick, slot, f.chars[1], now)

	var ids []uuid.UUID
	require.NoError(t, runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		var err error
		ids, err = m.CreateGuildParties(ctx, tx, f.guild, now, f.plans[:2])
		return err
	}))
	require.Len(t, ids, 2)
	var matched int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM party.party_members WHERE character_id=$1 AND left_at IS NULL AND party_id = ANY($2)`, f.chars[1], ids).Scan(&matched))
	require.Equal(t, 2, matched)
}

// 兩支內容不同的公會隊伍一起解散時，每隊的撤銷訂閱、通知與列表事件都要落在自己的收件者與房間。
func TestCloseGuildParties_EachPartyGetsItsOwnOutputs(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	m := newPartyTestModule(t, pool, runner, clk)
	now := clk.Now()
	guild, run, boss := uuid.New(), uuid.New(), uuid.New()
	start := time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)
	accounts := map[string]uuid.UUID{}
	chars := map[string]uuid.UUID{}
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO catalog.job_classes(id,name) VALUES (100,'戰士')`)
	exec(`INSERT INTO catalog.raid_targets(id,kind,name,sort_order) VALUES ($1,'BOSS','練習首領',1)`, boss)
	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		accounts[name] = uuid.New()
		chars[name] = uuid.New()
		exec(`INSERT INTO identity.accounts(id,kind,created_at) VALUES ($1,'MEMBER',$2)`, accounts[name], now)
		exec(`INSERT INTO identity.characters(id,account_id,name,player_code,job_class_id,level,is_primary,created_at,updated_at) VALUES ($1,$2,$3,NULL,100,90,true,$4,$4)`, chars[name], accounts[name], "角色"+name, now)
	}
	exec(`INSERT INTO guild.guilds(id,name,join_mode,min_level,is_active,created_at,updated_at) VALUES ($1,'公會','OPEN',0,true,$2,$2)`, guild, now)
	// A 會長、B 幹部在隊；G 是幹部但不在任何隊伍；C 是一般會員。
	exec(`INSERT INTO guild.guild_members(guild_id,account_id,role,joined_at) VALUES ($1,$2,'LEADER',$6),($1,$3,'OFFICER',$6),($1,$4,'OFFICER',$6),($1,$5,'MEMBER',$6)`,
		guild, accounts["A"], accounts["B"], accounts["G"], accounts["C"], now)
	exec(`INSERT INTO guild.guild_match_runs(id,guild_id,cycle_start,mode,status,plan,revision,created_at) VALUES ($1,$2,$3,'MANUAL','DRAFT','{"parties":[{},{}]}',1,$4)`, run, guild, start, now)
	plans := []party.GuildPartyPlan{
		{RunID: run, BossID: boss, LeaderCharacterID: chars["A"], Title: "練習首領", ScheduledAt: start, MinLevel: 1, Slots: []party.GuildPartySlot{
			{CharacterID: chars["A"]}, {CharacterID: chars["B"]}, {CharacterID: chars["C"]},
		}},
		{RunID: run, BossID: boss, LeaderCharacterID: chars["B"], Title: "練習首領", ScheduledAt: start.Add(time.Hour), MinLevel: 1, Slots: []party.GuildPartySlot{
			{CharacterID: chars["B"]}, {CharacterID: chars["A"]},
		}},
	}
	var ids []uuid.UUID
	setup := newPartyTestModule(t, pool, runner, clk)
	require.NoError(t, runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		var err error
		ids, err = setup.CreateGuildParties(ctx, tx, guild, now, plans)
		return err
	}))
	p0, p1 := ids[0], ids[1]
	// 隊伍 0：D 有隊聊資格、E 沒有；隊伍 1：D 沒有隊聊資格、F 有待審申請。兩隊都有密碼授權與隊聊。
	exec(`INSERT INTO party.party_visitors(party_id,character_id,password_verified,entered_at,chat_after_id) VALUES ($1,$2,false,$4,0),($1,$3,false,$4,NULL),($5,$2,false,$4,NULL)`,
		p0, chars["D"], chars["E"], now, p1)
	exec(`INSERT INTO party.party_applications(id,party_id,character_id,status,created_at) VALUES ($1,$2,$3,'PENDING',$4)`, uuid.New(), p1, chars["F"], now)
	exec(`INSERT INTO party.party_password_grants(party_id,account_id,granted_at,expires_at) VALUES ($1,$3,$4,$5),($2,$3,$4,$5)`, p0, p1, accounts["H"], now, now.Add(time.Hour))
	exec(`INSERT INTO messaging.chat_messages(channel_type,channel_id,sender_character_id,client_msg_id,body,body_html,created_at) VALUES ('PARTY',$1,$3,$4,'hi',NULL,$5),('PARTY',$2,$3,$6,'yo',NULL,$5)`,
		p0, p1, chars["A"], uuid.New(), now, uuid.New())
	exec(`DELETE FROM platform.outbox_events`)
	exec(`DELETE FROM messaging.notifications`)

	require.NoError(t, runner.Run(ctx, func(ctx context.Context, tx db.Tx) error { return m.CloseGuildParties(ctx, tx, guild) }))

	collect := func(sql string, args ...any) []string {
		t.Helper()
		rows, err := pool.Query(ctx, sql, args...)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
		return out
	}
	acct := func(name string) string { return "account:" + accounts[name].String() }
	room := func(id uuid.UUID) string { return "party:" + id.String() }
	both := func(id uuid.UUID) string { return fmt.Sprintf(`{"rooms": ["party:%s", "party:%s:chat"]}`, id, id) }
	only := func(id uuid.UUID) string { return fmt.Sprintf(`{"room": "party:%s"}`, id) }
	var rev0, rev1 int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT (SELECT revision FROM party.parties WHERE id=$1),(SELECT revision FROM party.parties WHERE id=$2)`, p0, p1).Scan(&rev0, &rev1))
	require.Equal(t, int64(2), rev0)
	require.Equal(t, int64(2), rev1)
	closedData := func(id uuid.UUID, rev int64) string {
		return fmt.Sprintf(`{"party_id": "%s", "revision": %d, "close_reason": "GUILD_DISBANDED"}`, id, rev)
	}
	listData := func(id uuid.UUID, rev int64) string {
		return fmt.Sprintf(`{"party_id": "%s", "revision": %d}`, id, rev)
	}
	events := collect(`SELECT room||'|'||type||'|'||data::text FROM platform.outbox_events WHERE type <> 'notification.created'`)
	require.ElementsMatch(t, []string{
		room(p0) + "|party.closed|" + closedData(p0, rev0),
		room(p1) + "|party.closed|" + closedData(p1, rev1),
		"guild:" + guild.String() + "|parties.changed|" + listData(p0, rev0),
		"guild:" + guild.String() + "|parties.changed|" + listData(p1, rev1),
		// 隊伍 0 的成員 A、B、C 同時收回狀態與隊聊；未在隊的幹部 G 只收回狀態；D 有隊聊資格，E 只有狀態。
		acct("A") + "|subscription.revoked|" + both(p0), acct("B") + "|subscription.revoked|" + both(p0), acct("C") + "|subscription.revoked|" + both(p0),
		acct("G") + "|subscription.revoked|" + only(p0), acct("D") + "|subscription.revoked|" + both(p0), acct("E") + "|subscription.revoked|" + only(p0),
		// 隊伍 1 只有 A、B 在隊；C 不是幹部也不在隊，不收撤銷；D 在這隊沒有隊聊資格。
		acct("A") + "|subscription.revoked|" + both(p1), acct("B") + "|subscription.revoked|" + both(p1),
		acct("G") + "|subscription.revoked|" + only(p1), acct("D") + "|subscription.revoked|" + only(p1),
	}, events)
	require.ElementsMatch(t, []string{
		accounts["A"].String() + "|party.closed|" + p0.String(), accounts["B"].String() + "|party.closed|" + p0.String(), accounts["C"].String() + "|party.closed|" + p0.String(),
		accounts["A"].String() + "|party.closed|" + p1.String(), accounts["B"].String() + "|party.closed|" + p1.String(),
		accounts["F"].String() + "|party.application_auto_cancelled|" + p1.String(),
	}, collect(`SELECT account_id||'|'||type||'|'||(data->>'party_id') FROM messaging.notifications`))
	require.Equal(t, []string{"0|0|0|0"}, collect(`SELECT (SELECT count(*) FROM party.party_visitors)||'|'||(SELECT count(*) FROM party.party_password_grants)||'|'||
	    (SELECT count(*) FROM messaging.chat_messages)||'|'||(SELECT count(*) FROM party.party_applications WHERE status='PENDING')`))
}
