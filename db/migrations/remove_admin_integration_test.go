//go:build integration

// 用途：驗證移除管理權限時保留會員與公開內容，無法安全移除系統帳號時整筆中止，並可降回原本的結構。

package migrations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	beforeAdminRemoval   = 20261222060000
	demoAnnouncementID   = "01900000-0000-7000-8000-000000000401"
	demoAnnouncementText = "歡迎來到 OneShort！你可以加入示範隊伍，或建立自己的隊伍招募夥伴。"
)

var telegramSystemID = uuid.MustParse("01900000-0000-7000-8000-000000000402")

// adminEraDB 回到仍有管理權限與系統帳號的結構，供驗證移除過程及更早的 migration。
func adminEraDB(t *testing.T) (*db.Pool, *db.Migrator) {
	t.Helper()
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, m.Close()) })
	require.NoError(t, m.DownTo(t.Context(), beforeAdminRemoval))
	return pool, m
}

// upToAdminEra 重新套用早期 migration，並停在移除管理權限之前的結構。
func upToAdminEra(ctx context.Context, m *db.Migrator) error {
	if err := m.Up(ctx); err != nil {
		return err
	}
	return m.DownTo(ctx, beforeAdminRemoval)
}

func adminSchemaExists(t *testing.T, pool *db.Pool) bool {
	t.Helper()
	var column, updates, marker bool
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT
		EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema='identity' AND table_name='accounts' AND column_name='is_admin'),
		to_regclass('moderation.telegram_updates') IS NOT NULL,
		to_regclass('moderation.demo_announcement_seed') IS NOT NULL`).Scan(&column, &updates, &marker))
	require.Equal(t, column, updates)
	require.Equal(t, column, marker)
	return column
}

func TestRemoveAdminMigration_KeepsMembersAndContent(t *testing.T) {
	pool, m := adminEraDB(t)
	ctx := t.Context()
	admin, byAdmin, bySystem, notice, ban := newID(), newID(), newID(), newID(), newID()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO identity.accounts (id, kind, is_admin, account_name, pin_hash, created_at) VALUES ($1, 'MEMBER', true, 'KEEPME', 'h', $2)`, []any{admin, now}},
		{insertSystemAnnouncement, []any{byAdmin, "會員發布", admin, now}},
		{insertSystemAnnouncement, []any{bySystem, "機器人發布", telegramSystemID, now}},
		{insertSystemAnnouncement, []any{demoAnnouncementID, demoAnnouncementText, admin, now}},
		{insertSystemNotice, []any{notice, "機器人跑馬燈", telegramSystemID, now}},
		{`INSERT INTO moderation.demo_announcement_seed (singleton) VALUES (true)`, nil},
		{`INSERT INTO moderation.telegram_updates (update_id, received_at) VALUES (1, $1)`, []any{now}},
		{`INSERT INTO identity.bans (id, provider, subject, banned_by, created_at) VALUES ($1, 'DISCORD', '123', $2, $3)`, []any{ban, admin, now}},
	} {
		_, err := pool.Exec(ctx, q.sql, q.args...)
		require.NoError(t, err)
	}

	for range 2 {
		require.NoError(t, m.Up(ctx))
		require.False(t, adminSchemaExists(t, pool))
		var ok bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT
			(SELECT array_agg(id) = ARRAY[$1::uuid] FROM identity.accounts WHERE kind='MEMBER' AND pin_hash='h')
			AND (SELECT count(*) = 1 FROM identity.accounts)
			AND (SELECT count(*) = 2 FROM moderation.announcements)
			AND EXISTS (SELECT 1 FROM moderation.announcements WHERE id=$2 AND created_by=$1 AND content='會員發布')
			AND EXISTS (SELECT 1 FROM moderation.announcements WHERE id=$3 AND created_by IS NULL AND content='機器人發布')
			AND EXISTS (SELECT 1 FROM moderation.notices WHERE id=$4 AND created_by IS NULL AND active)
			AND EXISTS (SELECT 1 FROM identity.bans WHERE id=$5 AND banned_by=$1)`,
			admin, byAdmin, bySystem, notice, ban).Scan(&ok))
		require.True(t, ok, "會員、公告、跑馬燈與封禁必須保留，只移除系統帳號與未修改的示範公告")

		require.NoError(t, m.DownTo(ctx, beforeAdminRemoval))
		require.True(t, adminSchemaExists(t, pool))
		require.NoError(t, pool.QueryRow(ctx, `SELECT
			(SELECT array_agg(id) = ARRAY[$1::uuid] FROM identity.accounts WHERE is_admin)
			AND NOT EXISTS (SELECT 1 FROM moderation.demo_announcement_seed)
			AND NOT EXISTS (SELECT 1 FROM moderation.telegram_updates)`, telegramSystemID).Scan(&ok))
		require.True(t, ok, "降版只補回系統帳號，不自動恢復原本會員的管理權限")
	}
}

func TestRemoveAdminMigration_KeepsEditedDemoAnnouncement(t *testing.T) {
	pool, m := adminEraDB(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, insertSystemAnnouncement, demoAnnouncementID, "管理員已修改", nil, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO moderation.demo_announcement_seed (singleton) VALUES (true)`)
	require.NoError(t, err)
	require.NoError(t, m.Up(ctx))
	require.NoError(t, m.DownTo(ctx, beforeAdminRemoval))
	var content string
	var marked bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT content, EXISTS (SELECT 1 FROM moderation.demo_announcement_seed)
		FROM moderation.announcements WHERE id=$1`, demoAnnouncementID).Scan(&content, &marked))
	require.Equal(t, "管理員已修改", content)
	require.True(t, marked, "公告仍在時要補回建立紀錄")
}

func TestRemoveAdminMigration_StopsWhenSystemAccountIsUsed(t *testing.T) {
	const report = `INSERT INTO moderation.bug_reports (id, title, description, created_at, updated_at, visibility, hidden_at, hidden_by)
		VALUES ($1, '回報', '內容', $3, $3, 'HIDDEN', $3, $2)`
	for name, tc := range map[string]struct{ insert, want string }{
		"隱藏回報":  {report, "隱藏紀錄"},
		"登入方式":  {`INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at) VALUES ($1, $2, 'DISCORD', '123', $3)`, "玩家資料"},
		"已合併帳號": {`INSERT INTO identity.accounts (id, kind, merged_into, created_at) VALUES ($1, 'MEMBER', $2, $3)`, "玩家資料"},
	} {
		t.Run(name, func(t *testing.T) {
			pool, m := adminEraDB(t)
			ctx := t.Context()
			_, err := pool.Exec(ctx, tc.insert, newID(), telegramSystemID, now)
			require.NoError(t, err)
			require.ErrorContains(t, m.Up(ctx), tc.want)
			require.True(t, adminSchemaExists(t, pool))
			var kept bool
			require.NoError(t, pool.QueryRow(ctx, `SELECT is_admin FROM identity.accounts WHERE id=$1`, telegramSystemID).Scan(&kept))
			require.True(t, kept)
		})
	}
}

func TestRemoveAdminMigration_AllowsMissingSystemAccount(t *testing.T) {
	pool, m := adminEraDB(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, `DELETE FROM identity.accounts WHERE id=$1`, telegramSystemID)
	require.NoError(t, err)
	require.NoError(t, m.Up(ctx))
	require.False(t, adminSchemaExists(t, pool))
}

func TestRemoveAdminMigration_DownRestoresGuestRestriction(t *testing.T) {
	pool, _ := adminEraDB(t)
	_, err := pool.Exec(t.Context(), `INSERT INTO identity.accounts (id, kind, is_admin, created_at) VALUES ($1, 'GUEST', true, $2)`, newID(), now)
	require.True(t, db.IsCheckViolation(err, "accounts_is_admin_ck"), "%v", err)
}
