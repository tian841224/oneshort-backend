//go:build integration

// 用途：以 PostgreSQL 驗證公會配對設定三張資料表的約束、外鍵級聯、索引與升降版往返。

package migrations_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func insertCatalogBoss(t *testing.T, tx pgx.Tx) uuid.UUID {
	t.Helper()
	id := newID()
	_, err := tx.Exec(context.Background(),
		`INSERT INTO catalog.raid_targets (id, kind, name, is_enabled, sort_order) VALUES ($1, 'BOSS', $2, true, 1)`,
		id, "目標-"+id.String()[:8],
	)
	require.NoError(t, err)
	return id
}

func TestGuildMatchingSetupSchema_BossConfigsConstraints(t *testing.T) {
	pool := identityDB(t)
	cases := []struct {
		name       string
		constraint string
		is         func(error, string) bool
		over       map[string]any
		badGuild   bool
		badTarget  bool
	}{
		{"人數上限為 0", "guild_boss_configs_max_members_ck", db.IsCheckViolation, map[string]any{"max_members": 0}, false, false},
		{"人數上限超過 6", "guild_boss_configs_max_members_ck", db.IsCheckViolation, map[string]any{"max_members": 7}, false, false},
		{"最低等級為 0", "guild_boss_configs_min_level_ck", db.IsCheckViolation, map[string]any{"min_level": 0}, false, false},
		{"最低等級超過 200", "guild_boss_configs_min_level_ck", db.IsCheckViolation, map[string]any{"min_level": 201}, false, false},
		{"job_slots 非陣列", "guild_boss_configs_job_slots_ck", db.IsCheckViolation, map[string]any{"job_slots": `{}`}, false, false},
		{"公會不存在", "guild_boss_configs_guild_id_fk", db.IsForeignKeyViolation, nil, true, false},
		{"目標不存在", "guild_boss_configs_raid_target_id_fk", db.IsForeignKeyViolation, nil, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
				gid := newID()
				if !tc.badGuild {
					gid = mustGuild(t, tx, nil)
				}
				tid := newID()
				if !tc.badTarget {
					tid = insertCatalogBoss(t, tx)
				}
				return insertRow(tx, "guild.guild_boss_configs", merged(map[string]any{
					"guild_id":       gid,
					"raid_target_id": tid,
					"max_members":    6,
					"min_level":      1,
					"job_slots":      `[]`,
					"enabled":        true,
					"updated_at":     now,
				}, tc.over))
			})
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反 %s，實際: %v", tc.constraint, err)
		})
	}
}

func TestGuildMatchingSetupSchema_PreferencesAndParticipationsConstraints(t *testing.T) {
	pool := identityDB(t)
	validBits := "1" + strings.Repeat("0", 335)
	zeroBits := strings.Repeat("0", 336)
	validCycle := gamecalendar.NextCycle(now).Start

	t.Run("偏好空 boss_ids", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			return insertRow(tx, "guild.guild_member_preferences", map[string]any{
				"guild_id":      mustGuild(t, tx, nil),
				"character_id":  f.memberChar,
				"boss_ids":      []uuid.UUID{},
				"time_slots":    validBits,
				"auto_schedule": true,
				"updated_at":    now,
			})
		})
		require.True(t, db.IsCheckViolation(err, "guild_member_preferences_boss_ids_ck"), "%v", err)
	})

	t.Run("偏好全為 0 的時段", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			return insertRow(tx, "guild.guild_member_preferences", map[string]any{
				"guild_id":      mustGuild(t, tx, nil),
				"character_id":  f.memberChar,
				"boss_ids":      []uuid.UUID{newID()},
				"time_slots":    zeroBits,
				"auto_schedule": true,
				"updated_at":    now,
			})
		})
		require.True(t, db.IsCheckViolation(err, "guild_member_preferences_time_slots_ck"), "%v", err)
	})

	t.Run("偏好角色不存在", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			return insertRow(tx, "guild.guild_member_preferences", map[string]any{
				"guild_id":      mustGuild(t, tx, nil),
				"character_id":  newID(),
				"boss_ids":      []uuid.UUID{newID()},
				"time_slots":    validBits,
				"auto_schedule": true,
				"updated_at":    now,
			})
		})
		require.True(t, db.IsForeignKeyViolation(err, "guild_member_preferences_character_id_fk"), "%v", err)
	})

	t.Run("週期確認非台灣週一 00:00", func(t *testing.T) {
		cases := map[string]time.Time{
			"週二 00:00":     validCycle.Add(24 * time.Hour),
			"週一 00:01":     validCycle.Add(time.Minute),
			"UTC 週一 00:00": time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		}
		for name, badStart := range cases {
			t.Run(name, func(t *testing.T) {
				err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
					return insertRow(tx, "guild.guild_weekly_participations", map[string]any{
						"guild_id":     mustGuild(t, tx, nil),
						"character_id": f.memberChar,
						"cycle_start":  badStart,
						"confirmed_at": now,
					})
				})
				require.True(t, db.IsCheckViolation(err, "guild_weekly_participations_cycle_start_ck"), "%v", err)
			})
		}
	})

	t.Run("合法寫入與刪除公會或角色時級聯清除", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			gid := mustGuild(t, tx, nil)
			tid := insertCatalogBoss(t, tx)
			require.NoError(t, insertRow(tx, "guild.guild_boss_configs", map[string]any{
				"guild_id": gid, "raid_target_id": tid, "max_members": 6, "min_level": 1,
				"job_slots": `[{"job_class_ids":[100],"count":1,"max_count":2}]`, "enabled": true, "updated_at": now,
			}))
			require.NoError(t, insertRow(tx, "guild.guild_member_preferences", map[string]any{
				"guild_id": gid, "character_id": f.memberChar, "boss_ids": []uuid.UUID{tid},
				"time_slots": validBits, "auto_schedule": true, "updated_at": now,
			}))
			require.NoError(t, insertRow(tx, "guild.guild_weekly_participations", map[string]any{
				"guild_id": gid, "character_id": f.memberChar, "cycle_start": validCycle, "confirmed_at": now,
			}))

			mustExec(t, tx, `DELETE FROM identity.characters WHERE id = $1`, f.memberChar)
			var cnt int
			require.NoError(t, tx.QueryRow(context.Background(), `SELECT count(*) FROM guild.guild_member_preferences WHERE guild_id = $1`, gid).Scan(&cnt))
			require.Zero(t, cnt)
			require.NoError(t, tx.QueryRow(context.Background(), `SELECT count(*) FROM guild.guild_weekly_participations WHERE guild_id = $1`, gid).Scan(&cnt))
			require.Zero(t, cnt)

			// 有 BOSS 設定引用目標時，刪除 catalog.raid_targets 應受 RESTRICT 保護。
			mustExec(t, tx, `SAVEPOINT restrict_check`)
			_, err := tx.Exec(context.Background(), `DELETE FROM catalog.raid_targets WHERE id = $1`, tid)
			require.True(t, db.IsForeignKeyViolation(err, "guild_boss_configs_raid_target_id_fk"), "%v", err)
			mustExec(t, tx, `ROLLBACK TO SAVEPOINT restrict_check`)

			mustExec(t, tx, `DELETE FROM guild.guilds WHERE id = $1`, gid)
			require.NoError(t, tx.QueryRow(context.Background(), `SELECT count(*) FROM guild.guild_boss_configs WHERE guild_id = $1`, gid).Scan(&cnt))
			require.Zero(t, cnt)
			return nil
		})
		require.NoError(t, err)
	})
}

func TestGuildMatchingSetupMigration_DownAndUp(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	ctx := t.Context()
	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261214115207))
		var removed bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('guild.guild_boss_configs') IS NULL
			AND to_regclass('guild.guild_member_preferences') IS NULL
			AND to_regclass('guild.guild_weekly_participations') IS NULL`).Scan(&removed))
		require.True(t, removed)

		require.NoError(t, m.Up(ctx))
		var restored bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('guild.guild_boss_configs') IS NOT NULL
			AND to_regclass('guild.guild_member_preferences') IS NOT NULL
			AND to_regclass('guild.guild_weekly_participations') IS NOT NULL`).Scan(&restored))
		require.True(t, restored)
	}
}
