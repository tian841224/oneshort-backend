//go:build integration

// 用途：驗證移除 session 資料表時保留帳號、清掉待確認的 Discord 升級，並可降回與原本相同的結構。

package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/db/migrations"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const beforeSessionRemoval = 20261223020000

// sessionSchema 描述兩張相關資料表的欄位、約束與索引，供比較結構是否相同。
func sessionSchema(t *testing.T, pool *db.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT format('%s.%s %s %s 可為空=%s 預設=%s', table_name, ordinal_position, column_name, data_type, is_nullable, column_default)
		FROM information_schema.columns
		WHERE table_schema = 'identity' AND table_name IN ('sessions', 'pending_discord_upgrades')
		UNION ALL
		SELECT format('%s %s %s', conrelid::regclass, conname, pg_get_constraintdef(oid))
		FROM pg_constraint
		WHERE conrelid IN (to_regclass('identity.sessions'), to_regclass('identity.pending_discord_upgrades'))
		UNION ALL
		SELECT indexdef FROM pg_indexes
		WHERE schemaname = 'identity' AND tablename IN ('sessions', 'pending_discord_upgrades')
		ORDER BY 1`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		out = append(out, line)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestSessionsMovedToRedisMigration_DownRestoresOriginalStructure(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := t.Context()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { require.NoError(t, sqlDB.Close()) }()
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	require.NoError(t, err)

	// 從空的資料庫重跑，取得原本 migration 建立的結構。
	_, err = provider.DownTo(ctx, 0)
	require.NoError(t, err)
	_, err = provider.UpTo(ctx, beforeSessionRemoval)
	require.NoError(t, err)
	original := sessionSchema(t, pool)
	require.Contains(t, original, "identity.sessions sessions_pk PRIMARY KEY (id)")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	require.NotEqual(t, original, sessionSchema(t, pool))
	_, err = provider.DownTo(ctx, beforeSessionRemoval)
	require.NoError(t, err)
	require.Equal(t, original, sessionSchema(t, pool))
}

func TestSessionsMovedToRedisMigration_KeepsAccounts(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := t.Context()
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { require.NoError(t, m.Close()) }()
	const insertPending = `INSERT INTO identity.pending_discord_upgrades
		(session_id, upgrade_id, token_hash, subject, expires_at) VALUES ($1, $2, decode(repeat('ab', 32), 'hex'), '123', $3)`
	guest := newID()
	_, err = pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'GUEST', $2)`, guest, now)
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, m.DownTo(ctx, beforeSessionRemoval))
		var sessions, pending int
		require.NoError(t, pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM identity.sessions),
			(SELECT count(*) FROM identity.pending_discord_upgrades)`).Scan(&sessions, &pending))
		require.Zero(t, sessions, "降版後須重新登入")
		require.Zero(t, pending, "找不到 session 的待確認升級不能留下")
		_, err = pool.Exec(ctx, insertPending, newID(), newID(), now)
		require.True(t, db.IsForeignKeyViolation(err, "pending_discord_upgrades_session_id_fk"), "%v", err)

		session := newID()
		_, err = pool.Exec(ctx, `INSERT INTO identity.sessions (id, token_hash, account_id, created_at, last_seen_at, expires_at)
			VALUES ($1, decode(repeat('cd', 32), 'hex'), $2, $3, $3, $3)`, session, guest, now)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, insertPending, session, newID(), now)
		require.NoError(t, err)

		require.NoError(t, m.Up(ctx))
		var removed, kept bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('identity.sessions') IS NULL,
			EXISTS (SELECT 1 FROM identity.accounts WHERE id = $1),
			(SELECT count(*) FROM identity.pending_discord_upgrades)`, guest).Scan(&removed, &kept, &pending))
		require.True(t, removed)
		require.True(t, kept)
		require.Zero(t, pending, "舊 session 的待確認升級不能沿用")
		_, err = pool.Exec(ctx, insertPending, newID(), newID(), now)
		require.NoError(t, err, "session 不在資料庫，不再檢查外鍵")
	}
}
