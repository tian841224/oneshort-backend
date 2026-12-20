//go:build integration

// 用途：從組裝根取得每週公會配對工作，以實際交易驗證補跑期限及逐公會重試。

package app_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func (s identityServer) weeklyMatchJob(t *testing.T) scheduler.Job {
	t.Helper()
	for _, job := range s.container.Jobs() {
		if job.Name == "guild.weekly-match" {
			return job
		}
	}
	t.Fatal("未註冊每週公會配對工作")
	return scheduler.Job{}
}

func TestGuildWeeklyMatch_CatchUpDeadline(t *testing.T) {
	s := newIdentityServer(t)
	job := s.weeklyMatchJob(t)
	require.Equal(t, "0 8 * * 4", job.Cron)
	require.Same(t, gamecalendar.Location, job.Location)
	require.NotNil(t, job.CatchUp)
	missed := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	monday := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	require.False(t, job.CatchUp(missed.Add(-time.Second), missed))
	require.True(t, job.CatchUp(missed, missed))
	require.True(t, job.CatchUp(monday.Add(-time.Nanosecond), missed))
	require.False(t, job.CatchUp(monday, missed))
	require.False(t, job.CatchUp(monday.Add(7*24*time.Hour), missed))
}

func TestGuildWeeklyMatch_CancelAndLateRun(t *testing.T) {
	f := newMatchingFixture(t)
	job := f.weeklyMatchJob(t)
	missed := f.clk.Now()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, job.Run(cancelled, missed), context.Canceled)

	f.clk.Set(time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC))
	require.NoError(t, job.Run(t.Context(), missed))
	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_runs")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
}

func (f matchingFixture) anotherWeeklyGuild(t *testing.T, maxMembers int) matchingFixture {
	t.Helper()
	f.guild = f.membershipGuild(t, f.leader, `{"name":"每週配對","join_mode":"OPEN"}`)
	f.joinGuildAs(t, f.member, f.guild, "{}", "JOINED")
	f.config(t, maxMembers, true, false)
	f.preference(t, f.leader, "[2]")
	f.preference(t, f.member, "[2]")
	return f
}

func TestGuildWeeklyMatch_DeadlineDuringAssignmentRead(t *testing.T) {
	f := newMatchingFixture(t)
	job := f.weeklyMatchJob(t)
	due := f.clk.Now()
	var err error
	f.advanceDuringAssignmentRead(t, time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC), func() {
		err = job.Run(t.Context(), due)
	})
	require.Error(t, err)
	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_runs")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.match.%'")
}

func TestGuildWeeklyMatch_RetryOnlyUnfinishedGuilds(t *testing.T) {
	f := newMatchingFixture(t)
	job := f.weeklyMatchJob(t)
	due := f.clk.Now()
	short := f.anotherWeeklyGuild(t, 3)
	manual := f.anotherWeeklyGuild(t, 2)
	draft := manual.draft(t)
	locked := f.anotherWeeklyGuild(t, 2)
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, "SELECT id FROM guild.guilds WHERE id=$1 FOR UPDATE", locked.weeklyGuildID())
	require.NoError(t, err)

	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.ErrorIs(t, job.Run(bounded, due), scheduler.ErrPartial)
	require.NoError(t, tx.Commit(ctx))
	f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_runs WHERE guild_id=$1 AND mode='SCHEDULED'
		AND status='GENERATED' AND created_by IS NULL AND cycle_start='2026-12-20T16:00:00Z'`, f.weeklyGuildID())
	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_runs WHERE guild_id=$1", locked.weeklyGuildID())
	f.requireGuildCount(t, 2, `SELECT count(*) FROM guild.guild_match_runs WHERE guild_id IN ($1, $2)
		AND mode='SCHEDULED' AND status='CANCELLED'`, short.weeklyGuildID(), manual.weeklyGuildID())
	require.Equal(t, draft, manual.match(t, http.MethodGet, "/current-draft", ""))
	f.requireGuildCount(t, 1, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.completed'")
	f.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned'")

	// 這兩個公會現在都能成團，但第一次排程已經處理完，不應在別的公會重試時重新分配。
	f.clk.Advance(10 * time.Minute)
	short.config(t, 2, true, false)
	manual.config(t, 3, true, false)
	manual.match(t, http.MethodPost, "", `{"dry_run":false}`)
	manual.config(t, 2, true, false)
	f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs WHERE id=$1 AND status='CANCELLED'", draft.ID)
	late := f.anotherWeeklyGuild(t, 2)
	require.NoError(t, job.Run(ctx, due))
	require.NoError(t, job.Run(ctx, due))
	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_runs WHERE guild_id=$1", late.weeklyGuildID())
	f.requireGuildCount(t, 4, "SELECT count(*) FROM guild.guild_match_runs WHERE mode='SCHEDULED'")
	f.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_match_runs WHERE status='GENERATED'")
	f.requireGuildCount(t, 1, `SELECT count(*) FROM party.parties WHERE guild_id=$1
		AND scheduled_at='2026-12-20T17:00:00Z' AND status='ACTIVE'`, locked.weeklyGuildID())
	f.requireGuildCount(t, 2, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.completed'")
	f.requireGuildCount(t, 4, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned'")
	f.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type='parties.changed'")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE room='parties:public'")
}

// 排程預讀名冊後才送出的偏好不在鎖定範圍內，這次配對略過該角色，其餘成員照常建隊。
func TestGuildWeeklyMatch_PreferenceAfterRosterReadIsSkipped(t *testing.T) {
	f := newMatchingFixture(t)
	job := f.weeklyMatchJob(t)
	late := f.identityServer.member(t, "RUNLATE", 130)
	f.joinGuildAs(t, late, f.guild, "{}", "JOINED")
	var err error
	f.raceOnAccountLock(t, f.leader, func() result {
		err = job.Run(t.Context(), f.clk.Now())
		return result{}
	}, func() {
		f.preference(t, late, "[2]")
	})
	require.NoError(t, err)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_runs WHERE guild_id=$1
		AND mode='SCHEDULED' AND status='GENERATED'`, f.weeklyGuildID())
	f.requireGuildCount(t, 1, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 2, "SELECT count(*) FROM party.party_members WHERE character_id IN ($1, $2)", f.leader.characterID, f.member.characterID)
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.party_members WHERE character_id=$1", late.characterID)
	f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_member_preferences WHERE character_id=$1", late.characterID)
}

func TestGuildWeeklyMatch_FailedWriteRollsBackAndRetries(t *testing.T) {
	f := newMatchingFixture(t)
	job := f.weeklyMatchJob(t)
	ctx := t.Context()
	due := f.clk.Now()
	_, err := f.pool.Exec(ctx, `ALTER TABLE guild.guild_match_run_parties
		ADD CONSTRAINT reject_assignment_ck CHECK (party_id IS NULL)`)
	require.NoError(t, err)
	err = job.Run(ctx, due)
	require.Error(t, err)
	require.NotErrorIs(t, err, scheduler.ErrPartial)
	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_runs")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 0, `SELECT count(*) FROM platform.outbox_events
		WHERE type IN ('parties.changed', 'guild.match.completed', 'guild.match.assigned')`)

	_, err = f.pool.Exec(ctx, "ALTER TABLE guild.guild_match_run_parties DROP CONSTRAINT reject_assignment_ck")
	require.NoError(t, err)
	f.clk.Advance(10 * time.Minute)
	require.NoError(t, job.Run(ctx, due))
	f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs WHERE mode='SCHEDULED' AND status='GENERATED'")
	f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_run_parties")
	f.requireGuildCount(t, 1, "SELECT count(*) FROM party.parties")
}

func TestGuildWeeklyMatch_ManualGenerationSkipsOnlyThatCycle(t *testing.T) {
	f := newMatchingFixture(t)
	job := f.weeklyMatchJob(t)
	f.config(t, 1, true, false)
	f.membershipRequest(t, f.member, http.MethodPut, f.guild+"/me/preferences", `{"items":[]}`, http.StatusOK)
	draft := f.draft(t)
	f.match(t, http.MethodPost, draft.generation(), `{"revision":1}`)
	f.preference(t, f.member, "[2]")
	require.NoError(t, job.Run(t.Context(), f.clk.Now()))
	f.requireGuildCount(t, 1, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs WHERE status='GENERATED' AND mode='MANUAL'")
	f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs WHERE status='CANCELLED' AND mode='SCHEDULED'")
	f.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.completed'")

	f.clk.Set(time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC))
	require.NoError(t, job.Run(t.Context(), f.clk.Now()))
	f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_runs
		WHERE mode='SCHEDULED' AND status='GENERATED' AND cycle_start='2026-12-27T16:00:00Z'`)
	f.requireGuildCount(t, 2, "SELECT count(*) FROM party.parties WHERE scheduled_at='2026-12-27T17:00:00Z'")
	f.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.completed'")
}

func TestGuildWeeklyMatch_CatchUpProcessesMultipleBatches(t *testing.T) {
	s := newIdentityServer(t)
	job := s.weeklyMatchJob(t)
	due := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	s.clk.Set(due)
	leader := s.member(t, "BATCH1", 90)
	_, err := s.pool.Exec(t.Context(), `WITH created AS (
		INSERT INTO guild.guilds (id, name, join_mode, min_level, is_active, created_by, created_at, updated_at)
		SELECT gen_random_uuid(), '分批配對', 'OPEN', 0, true, $1, $2, $2
		FROM generate_series(1, 101)
		RETURNING id
	)
	INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at)
	SELECT id, $1, 'LEADER', $2 FROM created`, s.membershipAccount(t, leader), due)
	require.NoError(t, err)
	s.clk.Set(time.Date(2026, 12, 20, 15, 59, 59, 0, time.UTC))
	require.NoError(t, job.Run(t.Context(), due))
	s.requireGuildCount(t, 101, `SELECT count(*) FROM guild.guild_match_runs
		WHERE mode='SCHEDULED' AND status='CANCELLED' AND cycle_start='2026-12-20T16:00:00Z'`)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
}
