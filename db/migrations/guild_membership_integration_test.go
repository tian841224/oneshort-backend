//go:build integration

// 用途：驗證入會申請的狀態、待審唯一性、有效會員檢視與降版。

package migrations_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func joinRequest(tx pgx.Tx, guildID, accountID uuid.UUID, over map[string]any) error {
	return insertRow(tx, "guild.guild_join_requests", merged(map[string]any{
		"id": newID(), "guild_id": guildID, "account_id": accountID, "status": "PENDING", "created_at": now,
	}, over))
}

func TestGuildMembershipSchema_PendingAndHistory(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		gid := mustGuild(t, tx, nil)
		for _, state := range []string{"ACCEPTED", "REJECTED", "CANCELLED"} {
			row := map[string]any{"status": state, "decided_at": now}
			if state != "CANCELLED" {
				row["decided_by"] = f.guest
			}
			if state == "REJECTED" {
				row["reason"] = strings.Repeat("字", 500)
			}
			require.NoError(t, joinRequest(tx, gid, f.member, row))
		}
		require.NoError(t, joinRequest(tx, gid, f.member, nil))
		require.NoError(t, joinRequest(tx, mustGuild(t, tx, nil), f.member, nil))
		return joinRequest(tx, gid, f.member, nil)
	})
	require.True(t, db.IsUniqueViolation(err, "guild_join_requests_pending_uq"), "%v", err)
}

func TestGuildMembershipSchema_InvalidRequests(t *testing.T) {
	pool := identityDB(t)
	for _, tc := range []struct {
		name, constraint string
		over             map[string]any
		is               func(error, string) bool
	}{
		{"公會不存在", "guild_id_fk", map[string]any{"guild_id": newID()}, db.IsForeignKeyViolation},
		{"申請人不存在", "account_id_fk", map[string]any{"account_id": newID()}, db.IsForeignKeyViolation},
		{"無效狀態", "status_ck", map[string]any{"status": "OTHER", "decided_at": now}, db.IsCheckViolation},
		{"待審已有決議", "decision_ck", map[string]any{"decided_at": now}, db.IsCheckViolation},
		{"已核准未記錄時間", "decision_ck", map[string]any{"status": "ACCEPTED"}, db.IsCheckViolation},
		{"決議早於申請", "decision_ck", map[string]any{"status": "REJECTED", "decided_at": now.Add(-time.Second)}, db.IsCheckViolation},
		{"自動取消不應填拒絕理由", "reason_ck", map[string]any{"status": "CANCELLED", "decided_at": now, "reason": "原因"}, db.IsCheckViolation},
		{"拒絕理由過長", "reason_ck", map[string]any{"status": "REJECTED", "decided_at": now, "reason": strings.Repeat("字", 501)}, db.IsCheckViolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				return joinRequest(tx, mustGuild(t, tx, nil), f.member, tc.over)
			})
			require.True(t, tc.is(err, "guild_join_requests_"+tc.constraint), "%v", err)
		})
	}
}

func TestGuildMembershipSchema_ActiveRolesAndRollback(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261214041112))
		var removed bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('guild.guild_join_requests') IS NULL
			AND to_regclass('guild.active_members_v') IS NULL AND to_regclass('guild.guild_members') IS NOT NULL
			AND to_regclass('party.member_periods_v') IS NULL
			AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='identity'
				AND table_name='character_profiles_v' AND column_name='created_at')`).Scan(&removed))
		require.True(t, removed)
		require.NoError(t, m.Up(ctx))
		var restored bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('party.member_periods_v') IS NOT NULL`).Scan(&restored))
		require.True(t, restored)
	}
	require.ErrorIs(t, inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		gid := mustGuild(t, tx, nil)
		require.NoError(t, insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.member, map[string]any{"role": "OFFICER"})))
		var role string
		require.NoError(t, tx.QueryRow(ctx, `SELECT role FROM guild.active_members_v WHERE guild_id=$1 AND account_id=$2`, gid, f.member).Scan(&role))
		require.Equal(t, "OFFICER", role)
		require.NoError(t, insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.guest, nil)))
		require.ErrorIs(t, tx.QueryRow(ctx, `SELECT role FROM guild.active_members_v WHERE guild_id=$1 AND account_id=$2`, gid, f.guest).Scan(&role), pgx.ErrNoRows)
		mustExec(t, tx, `UPDATE guild.guilds SET is_active=false WHERE id=$1`, gid)
		return tx.QueryRow(ctx, `SELECT role FROM guild.active_members_v WHERE guild_id=$1 AND account_id=$2`, gid, f.member).Scan(&role)
	}), pgx.ErrNoRows)
}
