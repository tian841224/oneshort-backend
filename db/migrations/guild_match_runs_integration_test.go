//go:build integration

// 用途：驗證配對草案與排程的唯一性、歷史紀錄、建隊來源和資料庫升降版。

package migrations_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func matchRunCols(guildID uuid.UUID, over map[string]any) map[string]any {
	return merged(map[string]any{
		"id": newID(), "guild_id": guildID, "cycle_start": time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC),
		"mode": "MANUAL", "status": "DRAFT", "plan": `{"parties":[{}]}`,
		"revision": 1, "created_at": now,
	}, over)
}

func TestGuildMatchRunsSchema(t *testing.T) {
	pool := identityDB(t)
	for _, tc := range []struct {
		name       string
		over       map[string]any
		constraint string
		check      func(error, string) bool
	}{
		{"週期不是台灣週一零時", map[string]any{"cycle_start": time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)}, "guild_match_runs_cycle_start_ck", db.IsCheckViolation},
		{"模式不明", map[string]any{"mode": "TEST"}, "guild_match_runs_mode_ck", db.IsCheckViolation},
		{"狀態不明", map[string]any{"status": "DONE"}, "guild_match_runs_status_ck", db.IsCheckViolation},
		{"排程沒有草案", map[string]any{"mode": "SCHEDULED"}, "guild_match_runs_scheduled_ck", db.IsCheckViolation},
		{"無效版本", map[string]any{"revision": 0}, "guild_match_runs_revision_ck", db.IsCheckViolation},
		{"空草案", map[string]any{"plan": `{"parties":[]}`}, "guild_match_runs_plan_ck", db.IsCheckViolation},
		{"計畫無隊伍欄位", map[string]any{"plan": `{}`}, "guild_match_runs_plan_ck", db.IsCheckViolation},
		{"已產生缺少時間", map[string]any{"status": "GENERATED"}, "guild_match_runs_generated_at_ck", db.IsCheckViolation},
		{"草案不可有生成時間", map[string]any{"generated_at": now}, "guild_match_runs_generated_at_ck", db.IsCheckViolation},
		{"缺少公會", map[string]any{"guild_id": newID()}, "guild_match_runs_guild_id_fk", db.IsForeignKeyViolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
				return insertRow(tx, "guild.guild_match_runs", matchRunCols(mustGuild(t, tx, nil), tc.over))
			})
			require.True(t, tc.check(err, tc.constraint), "%v", err)
		})
	}
	for _, scheduled := range []bool{false, true} {
		over := map[string]any{}
		constraint := "guild_match_runs_draft_uq"
		if scheduled {
			over = map[string]any{"mode": "SCHEDULED", "status": "CANCELLED", "plan": `{"parties":[]}`}
			constraint = "guild_match_runs_scheduled_uq"
		}
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			gid := mustGuild(t, tx, nil)
			for range 2 {
				require.NoError(t, insertRow(tx, "guild.guild_match_runs", matchRunCols(gid, map[string]any{"status": "GENERATED", "generated_at": now})))
			}
			require.NoError(t, insertRow(tx, "guild.guild_match_runs", matchRunCols(gid, over)))
			require.NoError(t, insertRow(tx, "guild.guild_match_runs", matchRunCols(mustGuild(t, tx, nil), over)))
			return insertRow(tx, "guild.guild_match_runs", matchRunCols(gid, over))
		})
		require.True(t, db.IsUniqueViolation(err, constraint), "%v", err)
	}
	err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
		gid := mustGuild(t, tx, nil)
		return insertRow(tx, "party.parties", partyCols(newID(), map[string]any{
			"guild_id": gid, "scope": "GUILD", "target_raid_id": insertCatalogBoss(t, tx), "generated_by_match_run_id": newID(),
		}))
	})
	require.True(t, db.IsForeignKeyViolation(err, "parties_generated_by_match_run_id_fk"), "%v", err)
}

func TestGuildMatchRunsSchema_PartyOwnership(t *testing.T) {
	pool := partyDB(t)
	mustRun := func(t *testing.T, tx pgx.Tx, guildID uuid.UUID) uuid.UUID {
		t.Helper()
		id := newID()
		require.NoError(t, insertRow(tx, "guild.guild_match_runs", matchRunCols(guildID, map[string]any{
			"id": id, "status": "GENERATED", "generated_at": now,
		})))
		return id
	}
	insertParty := func(tx pgx.Tx, id, guildID uuid.UUID, runID *uuid.UUID) error {
		return insertRow(tx, "party.parties", partyCols(id, map[string]any{
			"scope": "GUILD", "guild_id": guildID, "timing": "SCHEDULED", "scheduled_at": now.Add(time.Hour),
			"generated_by_match_run_id": runID,
		}))
	}
	link := func(tx pgx.Tx, partyID, runID uuid.UUID) error {
		return insertRow(tx, "guild.guild_match_run_parties", map[string]any{
			"party_id": partyID, "run_id": runID, "party_index": 0,
		})
	}

	t.Run("隊伍不能引用其他公會的批次", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			runID := mustRun(t, tx, mustGuild(t, tx, nil))
			return insertParty(tx, newID(), mustGuild(t, tx, nil), &runID)
		})
		require.True(t, db.IsForeignKeyViolation(err, "parties_generated_by_match_run_id_fk"), "%v", err)
	})
	t.Run("手動隊伍可建立但不能列入配對紀錄", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			guildID, partyID := mustGuild(t, tx, nil), newID()
			require.NoError(t, insertParty(tx, partyID, guildID, nil))
			return link(tx, partyID, mustRun(t, tx, guildID))
		})
		require.True(t, db.IsForeignKeyViolation(err, "guild_match_run_parties_party_id_fk"), "%v", err)
	})
	t.Run("同公會的隊伍不能列入其他批次", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			guildID, partyID := mustGuild(t, tx, nil), newID()
			runID := mustRun(t, tx, guildID)
			require.NoError(t, insertParty(tx, partyID, guildID, &runID))
			return link(tx, partyID, mustRun(t, tx, guildID))
		})
		require.True(t, db.IsForeignKeyViolation(err, "guild_match_run_parties_party_id_fk"), "%v", err)
	})
	t.Run("隊伍可列入所屬公會的來源批次", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			guildID, partyID := mustGuild(t, tx, nil), newID()
			runID := mustRun(t, tx, guildID)
			require.NoError(t, insertParty(tx, partyID, guildID, &runID))
			return link(tx, partyID, runID)
		})
		require.NoError(t, err)
	})
}

func TestGuildMatchRunsMigration_DownAndUp(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	ctx := t.Context()
	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261214153000))
		var removed bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('guild.guild_match_runs') IS NULL
			AND to_regclass('guild.guild_match_run_parties') IS NULL
			AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='party' AND table_name='parties' AND column_name='generated_by_match_run_id')
			AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='guild' AND table_name='guilds' AND column_name='require_discord')`).Scan(&removed))
		require.True(t, removed)
		require.NoError(t, m.Up(ctx))
		var restored bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('guild.guild_match_runs') IS NOT NULL
			AND to_regclass('guild.guild_match_run_parties') IS NOT NULL
			AND to_regclass('party.parties_guild_boss_schedule_idx') IS NOT NULL`).Scan(&restored))
		require.True(t, restored)
	}
}
