//go:build integration

// 用途：驗證 Telegram 系統帳號的升降版，保留原有會員、權限和已發布內容的作者。

package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const beforeTelegramAccount = 20261215165123

func telegramAccountDB(t *testing.T) (*db.Pool, *db.Migrator, uuid.UUID) {
	t.Helper()
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, m.Close()) })
	return pool, m, uuid.MustParse("01900000-0000-7000-8000-000000000402")
}

func TestTelegramSystemAccountMigration_DownAndUp(t *testing.T) {
	pool, m, id := telegramAccountDB(t)
	ctx := t.Context()
	other := newID()
	_, err := pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, is_admin, created_at)
		VALUES ($1, 'MEMBER', true, $2)`, other, now)
	require.NoError(t, err)

	check := func() {
		t.Helper()
		var valid bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM identity.accounts
			WHERE id=$1 AND kind='MEMBER' AND is_admin AND pin_hash IS NULL
			  AND created_at='2026-12-15 16:51:27+00' AND upgraded_at IS NULL
			  AND guest_expired_at IS NULL AND merged_into IS NULL
		) AND NOT EXISTS (SELECT 1 FROM identity.auth_identities WHERE account_id=$1)
		  AND NOT EXISTS (SELECT 1 FROM identity.characters WHERE account_id=$1)
		  AND NOT EXISTS (SELECT 1 FROM identity.sessions WHERE account_id=$1)`, id).Scan(&valid))
		require.True(t, valid, "須有獨立的系統管理員，且沒有登入方式、角色或 session")
	}
	check()
	for range 2 {
		require.NoError(t, m.DownTo(ctx, beforeTelegramAccount))
		var removed, retained bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT
			NOT EXISTS (SELECT 1 FROM identity.accounts WHERE id=$1),
			EXISTS (SELECT 1 FROM identity.accounts WHERE id=$2 AND is_admin)`, id, other).Scan(&removed, &retained))
		require.True(t, removed)
		require.True(t, retained)
		require.NoError(t, m.Up(ctx))
		check()
	}
}

func TestTelegramSystemAccountMigration_RejectsOccupiedID(t *testing.T) {
	pool, m, id := telegramAccountDB(t)
	ctx := t.Context()
	require.NoError(t, m.DownTo(ctx, beforeTelegramAccount))
	_, err := pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, pin_hash, created_at)
		VALUES ($1, 'MEMBER', 'existing', $2)`, id, now)
	require.NoError(t, err)
	err = m.Up(ctx)
	require.True(t, db.IsUniqueViolation(err, "accounts_pk"), "%v", err)
	var unchanged bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT NOT is_admin AND pin_hash='existing' AND created_at=$2
		FROM identity.accounts WHERE id=$1`, id, now).Scan(&unchanged))
	require.True(t, unchanged)
}

func TestTelegramSystemAccountMigration_PreservesAuthors(t *testing.T) {
	for _, tc := range []struct{ name, insert, read string }{
		{"公告", insertSystemAnnouncement, "SELECT created_by, content FROM moderation.announcements WHERE id=$1"},
		{"跑馬燈", insertSystemNotice, "SELECT created_by, content FROM moderation.notices WHERE id=$1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, m, id := telegramAccountDB(t)
			ctx := t.Context()
			item := newID()
			_, err := pool.Exec(ctx, tc.insert, item, "保留內容", id, now)
			require.NoError(t, err)
			require.Error(t, m.DownTo(ctx, beforeTelegramAccount))
			var author uuid.UUID
			var content string
			require.NoError(t, pool.QueryRow(ctx, tc.read, item).Scan(&author, &content))
			require.Equal(t, id, author)
			require.Equal(t, "保留內容", content)
		})
	}
}

func TestTelegramSystemAccountMigration_PreservesChangedAccount(t *testing.T) {
	pool, m, id := telegramAccountDB(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
		VALUES ($1, $2, 'DISCORD', '123', $3)`, newID(), id, now)
	require.NoError(t, err)
	require.Error(t, m.DownTo(ctx, beforeTelegramAccount))
	var subject string
	require.NoError(t, pool.QueryRow(ctx, "SELECT subject FROM identity.auth_identities WHERE account_id=$1", id).Scan(&subject))
	require.Equal(t, "123", subject)
}
