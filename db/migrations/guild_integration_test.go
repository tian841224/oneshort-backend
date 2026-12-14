//go:build integration

// 用途：以 PostgreSQL 驗證公會、成員、公告與公會隊伍的資料約束、索引、連帶刪除和升降版往返。

package migrations_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func guildCols(id uuid.UUID, over map[string]any) map[string]any {
	return merged(map[string]any{
		"id":               id,
		"name":             "楓葉公會",
		"description_html": nil,
		"icon_url":         nil,
		"join_mode":        "OPEN",
		"password_hash":    nil,
		"capacity":         nil,
		"min_level":        0,
		"is_active":        true,
		"created_by":       nil,
		"created_at":       now,
		"updated_at":       now,
	}, over)
}

func guildMemberCols(guildID, accountID uuid.UUID, over map[string]any) map[string]any {
	return merged(map[string]any{
		"guild_id":   guildID,
		"account_id": accountID,
		"role":       "MEMBER",
		"joined_at":  now,
	}, over)
}

func mustGuild(t *testing.T, tx pgx.Tx, over map[string]any) uuid.UUID {
	t.Helper()
	id := newID()
	require.NoError(t, insertRow(tx, "guild.guilds", guildCols(id, over)))
	return id
}

func TestGuildSchema_RejectsInvalidGuilds(t *testing.T) {
	pool := identityDB(t)
	cases := []struct {
		name       string
		constraint string
		is         func(error, string) bool
		over       map[string]any
	}{
		{"名稱為空", "guilds_name_ck", db.IsCheckViolation, map[string]any{"name": ""}},
		{"名稱超過 64 字", "guilds_name_ck", db.IsCheckViolation, map[string]any{"name": strings.Repeat("名", 65)}},
		{"簡介 HTML 為空字串", "guilds_description_html_ck", db.IsCheckViolation, map[string]any{"description_html": ""}},
		{"簡介 HTML 超過 4000 字", "guilds_description_html_ck", db.IsCheckViolation, map[string]any{"description_html": strings.Repeat("a", 4001)}},
		{"圖示使用 http://", "guilds_icon_url_ck", db.IsCheckViolation, map[string]any{"icon_url": "http://example.com/a.png"}},
		{"圖示只有協定頭", "guilds_icon_url_ck", db.IsCheckViolation, map[string]any{"icon_url": "https://"}},
		{"圖示超過 512 字", "guilds_icon_url_ck", db.IsCheckViolation, map[string]any{"icon_url": "https://" + strings.Repeat("a", 505)}},
		{"加入方式不合法", "guilds_join_mode_ck", db.IsCheckViolation, map[string]any{"join_mode": "INVITE"}},
		{"密碼模式缺少密碼雜湊", "guilds_password_hash_ck", db.IsCheckViolation, map[string]any{"join_mode": "PASSWORD"}},
		{"非密碼模式帶有密碼雜湊", "guilds_password_hash_ck", db.IsCheckViolation, map[string]any{"join_mode": "OPEN", "password_hash": "hash"}},
		{"人數上限為 0", "guilds_capacity_ck", db.IsCheckViolation, map[string]any{"capacity": 0}},
		{"人數上限超過 500", "guilds_capacity_ck", db.IsCheckViolation, map[string]any{"capacity": 501}},
		{"最低等級小於 0", "guilds_min_level_ck", db.IsCheckViolation, map[string]any{"min_level": -1}},
		{"最低等級超過 200", "guilds_min_level_ck", db.IsCheckViolation, map[string]any{"min_level": 201}},
		{"created_by 不存在", "guilds_created_by_fk", db.IsForeignKeyViolation, map[string]any{"created_by": newID()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
				return insertRow(tx, "guild.guilds", guildCols(newID(), tc.over))
			})
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反約束 %s，實際錯誤: %v", tc.constraint, err)
		})
	}
}

func TestGuildSchema_AcceptsBoundaryGuilds(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		if err := insertRow(tx, "guild.guilds", guildCols(newID(), map[string]any{
			"name":             strings.Repeat("公", 64),
			"description_html": strings.Repeat("字", 4000),
			"icon_url":         "https://" + strings.Repeat("a", 504),
			"join_mode":        "PASSWORD",
			"password_hash":    "hash",
			"capacity":         500,
			"min_level":        200,
			"created_by":       f.member,
		})); err != nil {
			return err
		}
		return insertRow(tx, "guild.guilds", guildCols(newID(), map[string]any{
			"join_mode": "APPROVAL",
			"capacity":  1,
			"min_level": 0,
			"is_active": false,
		}))
	})
	require.NoError(t, err)
}

func TestGuildSchema_MemberConstraintsAndFKs(t *testing.T) {
	pool := identityDB(t)
	cases := []struct {
		name       string
		constraint string
		is         func(error, string) bool
		run        func(tx pgx.Tx, f fixture) error
	}{
		{"職務不合法", "guild_members_role_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			gid := mustGuild(t, tx, nil)
			return insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.member, map[string]any{"role": "ADMIN"}))
		}},
		{"公會不存在", "guild_members_guild_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, f fixture) error {
			return insertRow(tx, "guild.guild_members", guildMemberCols(newID(), f.member, nil))
		}},
		{"帳號不存在", "guild_members_account_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, _ fixture) error {
			gid := mustGuild(t, tx, nil)
			return insertRow(tx, "guild.guild_members", guildMemberCols(gid, newID(), nil))
		}},
		{"同公會不能有兩位會長", "guild_members_leader_uq", db.IsUniqueViolation, func(tx pgx.Tx, f fixture) error {
			gid := mustGuild(t, tx, nil)
			require.NoError(t, insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.member, map[string]any{"role": "LEADER"})))
			return insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.guest, map[string]any{"role": "LEADER"}))
		}},
		{"同帳號不能重複加入同公會", "guild_members_pk", db.IsUniqueViolation, func(tx pgx.Tx, f fixture) error {
			gid := mustGuild(t, tx, nil)
			require.NoError(t, insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.member, map[string]any{"role": "LEADER"})))
			return insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.member, map[string]any{"role": "MEMBER"}))
		}},
		{"公會隊伍指向不存在的公會", "parties_guild_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, _ fixture) error {
			_, err := tx.Exec(context.Background(), `INSERT INTO catalog.raid_targets (id, kind, name, is_enabled, sort_order) VALUES ($1, 'BOSS', '炎魔', true, 1)`, partyRaidID)
			require.NoError(t, err)
			return insertRow(tx, "party.parties", partyCols(newID(), map[string]any{"scope": "GUILD", "guild_id": newID()}))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, tc.run)
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反約束 %s，實際錯誤: %v", tc.constraint, err)
		})
	}
}

func TestGuildSchema_CascadesAndRestrict(t *testing.T) {
	pool := partyDB(t)
	// 1. 有公會隊伍引用時，刪除公會被 parties_guild_id_fk RESTRICT 擋下。
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		gid := mustGuild(t, tx, map[string]any{"created_by": f.member})
		mustParty(t, tx, map[string]any{"scope": "GUILD", "guild_id": gid})
		_, err := tx.Exec(context.Background(), `DELETE FROM guild.guilds WHERE id = $1`, gid)
		require.Error(t, err)
		require.True(t, db.IsForeignKeyViolation(err, "parties_guild_id_fk"))
		return nil
	})
	require.NoError(t, err)

	// 2. 刪除建立者帳號後，created_by 設為 NULL，且 guild_members 連帶刪除。
	err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		gid := mustGuild(t, tx, map[string]any{"created_by": f.member})
		require.NoError(t, insertRow(tx, "guild.guild_members", guildMemberCols(gid, f.member, map[string]any{"role": "LEADER"})))
		mustExec(t, tx, `DELETE FROM identity.accounts WHERE id = $1`, f.member)

		var createdBy *uuid.UUID
		require.NoError(t, tx.QueryRow(context.Background(), `SELECT created_by FROM guild.guilds WHERE id = $1`, gid).Scan(&createdBy))
		require.Nil(t, createdBy)

		var members int
		require.NoError(t, tx.QueryRow(context.Background(), `SELECT count(*) FROM guild.guild_members WHERE guild_id = $1`, gid).Scan(&members))
		require.Zero(t, members)
		return nil
	})
	require.NoError(t, err)
}

func TestGuildAnnouncement_Constraints(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	insert := func(tx pgx.Tx, guildID, authorID uuid.UUID, over map[string]any) error {
		return insertRow(tx, "guild.guild_announcements", merged(map[string]any{
			"id": newID(), "guild_id": guildID, "author_account_id": authorID,
			"title": "活動", "body_html": "集合", "created_at": now, "updated_at": now,
		}, over))
	}
	for _, tc := range []struct {
		name, constraint string
		over             map[string]any
		is               func(error, string) bool
	}{
		{"公會不存在", "guild_id_fk", map[string]any{"guild_id": newID()}, db.IsForeignKeyViolation},
		{"作者不存在", "author_account_id_fk", map[string]any{"author_account_id": newID()}, db.IsForeignKeyViolation},
		{"空白標題", "title_ck", map[string]any{"title": " \t\u3000"}, db.IsCheckViolation},
		{"標題過長", "title_ck", map[string]any{"title": strings.Repeat("字", 129)}, db.IsCheckViolation},
		{"空白內文", "body_html_ck", map[string]any{"body_html": ""}, db.IsCheckViolation},
		{"內文過長", "body_html_ck", map[string]any{"body_html": strings.Repeat("字", 20001)}, db.IsCheckViolation},
		{"更新時間早於建立", "updated_at_ck", map[string]any{"updated_at": now.Add(-time.Second)}, db.IsCheckViolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				return insert(tx, mustGuild(t, tx, nil), f.member, tc.over)
			})
			require.True(t, tc.is(err, "guild_announcements_"+tc.constraint), "%v", err)
		})
	}
	require.NoError(t, inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		gid := mustGuild(t, tx, nil)
		require.NoError(t, insert(tx, gid, f.member, map[string]any{
			"title": strings.Repeat("字", 128), "body_html": strings.Repeat("<b>字</b>", 2500),
		}))
		mustExec(t, tx, "DELETE FROM identity.accounts WHERE id=$1", f.member)
		var author *uuid.UUID
		var pinned bool
		require.NoError(t, tx.QueryRow(ctx, "SELECT author_account_id, pinned FROM guild.guild_announcements WHERE guild_id=$1", gid).Scan(&author, &pinned))
		require.Nil(t, author)
		require.False(t, pinned)
		mustExec(t, tx, "DELETE FROM guild.guilds WHERE id=$1", gid)
		var count int
		require.NoError(t, tx.QueryRow(ctx, "SELECT count(*) FROM guild.guild_announcements WHERE guild_id=$1", gid).Scan(&count))
		require.Zero(t, count)
		return nil
	}))
}

func TestGuildMigration_DownAndUp(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	ctx := t.Context()
	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261214015000))
		var exists bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = 'guild')`).Scan(&exists))
		require.False(t, exists)

		require.NoError(t, m.Up(ctx))
		require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = 'guild')`).Scan(&exists))
		require.True(t, exists)
		require.NoError(t, pool.QueryRow(ctx, "SELECT to_regclass('guild.guild_announcements') IS NOT NULL").Scan(&exists))
		require.True(t, exists)
	}
}
