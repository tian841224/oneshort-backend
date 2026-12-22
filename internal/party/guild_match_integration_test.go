//go:build integration

// 用途：驗證公會配對在呼叫端交易內建隊、送出列表事件，並依公會、帳號與場次查詢。

package party_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestCreateGuildParties_PreservesRosterAndUsesCallerTransaction(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	runner := db.NewRunner(pool, db.Hooks{})
	clk := testkit.NewClock()
	m := newPartyTestModule(t, pool, runner, clk)
	guild, run, boss := uuid.New(), uuid.New(), uuid.New()
	owner, other := uuid.New(), uuid.New()
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	start := time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)
	cycle := gamecalendar.Cycle{Start: start, End: start.Add(7 * 24 * time.Hour)}
	now := clk.Now()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO catalog.job_classes(id,name) VALUES (100,'戰士')`)
	exec(`INSERT INTO catalog.raid_targets(id,kind,name,sort_order) VALUES ($1,'BOSS','練習首領',1)`, boss)
	exec(`INSERT INTO identity.accounts(id,kind,created_at) VALUES ($1,'MEMBER',$3),($2,'MEMBER',$3)`, owner, other, now)
	exec(`INSERT INTO identity.characters(id,account_id,name,player_code,job_class_id,level,is_primary,created_at,updated_at)
	    VALUES ($1,$4,'主角色','AAAAA1',100,90,true,$6,$6),($2,$4,'分身',NULL,100,80,false,$6,$6),($3,$5,'其他','CCCCC1',100,80,true,$6,$6)`, a, b, c, owner, other, now)
	exec(`INSERT INTO guild.guilds(id,name,join_mode,min_level,is_active,created_at,updated_at)
	    VALUES ($1,'配對公會','OPEN',0,true,$2,$2)`, guild, now)
	exec(`INSERT INTO guild.guild_members(guild_id,account_id,role,joined_at) VALUES ($1,$2,'LEADER',$4),($1,$3,'MEMBER',$4)`, guild, owner, other, now)
	exec(`INSERT INTO guild.guild_match_runs(id,guild_id,cycle_start,mode,status,plan,revision,created_at)
	    VALUES ($1,$2,$3,'MANUAL','DRAFT','{"parties":[{},{}]}',1,$4)`, run, guild, start, now)

	plans := []party.GuildPartyPlan{
		{
			RunID: run, BossID: boss, LeaderCharacterID: b, Title: "練習首領", ScheduledAt: start, MinLevel: 70, AllowUnlinked: true,
			Slots: []party.GuildPartySlot{{CharacterID: a, JobClassIDs: []int16{100}, Required: true}, {CharacterID: b}, {CharacterID: c}},
		},
		{
			RunID: run, BossID: boss, LeaderCharacterID: b, Title: "練習首領", ScheduledAt: start.Add(time.Hour), MinLevel: 70,
			Slots: []party.GuildPartySlot{{}, {CharacterID: b}},
		},
	}
	stop := errors.New("配對完成前取消交易")
	err := runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		ids, err := m.CreateGuildParties(ctx, tx, guild, now, plans)
		if err != nil {
			return err
		}
		require.Len(t, ids, 2)
		require.NotEqual(t, ids[0], ids[1])
		var valid bool
		require.NoError(t, tx.QueryRow(ctx, `SELECT
		    (SELECT count(*) FROM party.parties WHERE guild_id=$1 AND generated_by_match_run_id=$2
		        AND kind='STANDARD' AND scope='GUILD' AND timing='SCHEDULED' AND type='BOSS' AND target_raid_id=$3
		        AND title='練習首領' AND NOT requires_password AND NOT requires_approval AND active_until=scheduled_at+interval '2 hours'
		        AND ((id=$4 AND status='ACTIVE' AND allow_unlinked) OR (id=$5 AND status='RECRUITING' AND NOT allow_unlinked)))=2
		    AND (SELECT count(*) FROM party.party_members WHERE party_id IN ($4,$5) AND NOT exclusive AND left_at IS NULL)=4
		    AND (SELECT count(*) FROM party.party_members m JOIN party.party_slots s ON s.party_id=m.party_id AND s.id=m.slot_id
		        WHERE s.party_id IN ($4,$5) AND s.slot_order=2 AND s.min_level=70 AND m.role='LEADER' AND m.character_id=$6)=2
		    AND EXISTS (SELECT 1 FROM party.party_slots WHERE party_id=$4 AND slot_order=1 AND is_required AND job_class_ids=ARRAY[100]::smallint[])
		    AND (SELECT count(*) FROM platform.outbox_events)=2
		    AND (SELECT count(DISTINCT data->>'party_id') FROM platform.outbox_events WHERE room=$7 AND type='parties.changed'
		        AND (data->>'party_id')::uuid IN ($4,$5))=2`, guild, run, boss, ids[0], ids[1], b, "guild:"+guild.String()).Scan(&valid))
		require.True(t, valid)

		assigned, err := m.ListGuildBossAssignments(ctx, tx, guild, cycle)
		require.NoError(t, err)
		require.ElementsMatch(t, []uuid.UUID{a, b, c}, assigned)
		schedule, err := m.ListAccountGuildSchedule(ctx, tx, owner, guild, start, cycle.End)
		require.NoError(t, err)
		playerCode := "AAAAA1"
		require.Len(t, schedule, 3)
		require.ElementsMatch(t, []party.GuildScheduleItem{
			{PartyID: ids[0], CharacterID: a, BossID: &boss, ScheduledAt: start, TargetName: "練習首領", CharacterName: "主角色", PlayerCode: &playerCode},
			{PartyID: ids[0], CharacterID: b, BossID: &boss, ScheduledAt: start, TargetName: "練習首領", CharacterName: "分身"},
		}, schedule[:2])
		require.Equal(t, party.GuildScheduleItem{PartyID: ids[1], CharacterID: b, BossID: &boss, ScheduledAt: start.Add(time.Hour), TargetName: "練習首領", CharacterName: "分身"}, schedule[2])
		return stop
	})
	require.ErrorIs(t, err, stop)
	var clean bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM party.parties) AND NOT EXISTS (SELECT 1 FROM platform.outbox_events)`).Scan(&clean))
	require.True(t, clean)
}

func TestGuildMatchQueries_FilterManualPartiesByScopeTimeAndRoster(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	m := newPartyTestModule(t, pool, db.NewRunner(pool, db.Hooks{}), clk)
	q := sqlcgen.New(pool)
	guild, other, account := uuid.New(), uuid.New(), uuid.New()
	now := clk.Now()
	start := time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO catalog.job_classes(id,name) VALUES (100,'戰士')`)
	exec(`INSERT INTO identity.accounts(id,kind,created_at) VALUES ($1,'MEMBER',$2)`, account, now)
	exec(`INSERT INTO guild.guilds(id,name,join_mode,min_level,is_active,created_at,updated_at)
	    VALUES ($1,'公會甲','OPEN',0,true,$3,$3),($2,'公會乙','OPEN',0,true,$3,$3)`, guild, other, now)
	exec(`INSERT INTO guild.guild_members(guild_id,account_id,role,joined_at) VALUES ($1,$3,'LEADER',$4),($2,$3,'LEADER',$4)`, guild, other, account, now)
	target := "手動目標"
	add := func(guildID uuid.UUID, at time.Time, typ string) (uuid.UUID, uuid.UUID) {
		t.Helper()
		characterID, partyID, slotID := uuid.New(), uuid.New(), uuid.New()
		exec(`INSERT INTO identity.characters(id,account_id,name,job_class_id,level,is_primary,created_at,updated_at)
		    VALUES ($1,$2,'角色',100,80,false,$3,$3)`, characterID, account, now)
		require.NoError(t, q.InsertParty(ctx, sqlcgen.InsertPartyParams{
			ID: partyID, Kind: "STANDARD", Scope: "GUILD", GuildID: &guildID, Timing: "SCHEDULED", ScheduledAt: &at, Type: typ,
			Title: "預約團", TargetCustomName: &target, Status: "ACTIVE", LastActivityAt: now, ActiveUntil: at.Add(24 * time.Hour), Revision: 1, CreatedAt: now,
		}))
		require.NoError(t, q.InsertSlot(ctx, sqlcgen.InsertSlotParams{ID: slotID, PartyID: partyID, SlotOrder: 1, JobClassIds: []int16{}}))
		require.NoError(t, q.InsertLeaderMember(ctx, sqlcgen.InsertLeaderMemberParams{ID: uuid.New(), PartyID: partyID, SlotID: &slotID, CharacterID: &characterID, JoinedAt: now}))
		return partyID, characterID
	}
	id, char := add(guild, start, "BOSS")
	add(other, start, "BOSS")
	add(guild, start.Add(-time.Second), "BOSS")
	add(guild, end, "BOSS")
	add(guild, start, "GROUP")
	hidden, _ := add(guild, start, "BOSS")
	exec(`UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1`, hidden)
	closed, _ := add(guild, start, "BOSS")
	exec(`UPDATE party.parties SET status='CLOSED', close_reason='LEADER_CLOSED', closed_at=$2 WHERE id=$1`, closed, now)
	left, _ := add(guild, start, "BOSS")
	exec(`UPDATE party.party_members SET left_at=$2,leave_reason='LEFT' WHERE party_id=$1`, left, now)

	assigned, err := m.ListGuildBossAssignments(ctx, pool, guild, gamecalendar.Cycle{Start: start, End: end})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{char}, assigned)
	exec(`UPDATE identity.characters SET name='新名稱' WHERE id=$1`, char)
	items, err := m.ListAccountGuildSchedule(ctx, pool, account, guild, start, end)
	require.NoError(t, err)
	require.Equal(t, []party.GuildScheduleItem{{PartyID: id, CharacterID: char, ScheduledAt: start, TargetName: target, CharacterName: "新名稱"}}, items)
	exec(`UPDATE identity.characters SET deleted_at=$2 WHERE id=$1`, char, now)
	items, err = m.ListAccountGuildSchedule(ctx, pool, account, guild, start, end)
	require.NoError(t, err)
	require.Empty(t, items)
}
