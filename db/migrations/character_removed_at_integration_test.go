//go:build integration

// 用途：驗證 identity.characters.removed_at 欄位、約束與升降版保護。

package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/db/migrations"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

const beforeCharacterRemovedAt = 20261223063000

func TestCharacterRemovedAtMigration_ConstraintsAndDownGuard(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	memberID := newID()
	_, err := pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, memberID, now)
	require.NoError(t, err)

	// 既有已停用且無玩家代碼的角色（removed_at IS NULL）合法。
	legacyID := newID()
	_, err = pool.Exec(ctx, `
		INSERT INTO identity.characters (id, account_id, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, player_code, removed_at)
		VALUES ($1, $2, '舊停用角色', $3, 10, false, $4, $4, $4, NULL, NULL)`,
		legacyID, memberID, jobClassID, now)
	require.NoError(t, err)

	// 約束拒絕：(a) removed_at 非空但 deleted_at IS NULL、(b) player_code IS NOT NULL、(c) is_primary = true。
	cases := []struct {
		name       string
		deletedAt  any
		playerCode any
		isPrimary  bool
	}{
		{"未停用卻標記刪除", nil, nil, false},
		{"仍有玩家代碼卻標記刪除", now, "DEL001", false},
		{"仍為主要角色卻標記刪除", now, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, `
				INSERT INTO identity.characters (id, account_id, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, player_code, removed_at)
				VALUES ($1, $2, '不合規', $3, 10, $4, $5, $5, $6, $7, $5)`,
				newID(), memberID, jobClassID, tc.isPrimary, now, tc.deletedAt, tc.playerCode)
			require.True(t, db.IsCheckViolation(err, "characters_removed_at_ck"), "預期 characters_removed_at_ck，實際：%v", err)
		})
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { require.NoError(t, sqlDB.Close()) }()
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	require.NoError(t, err)

	// 沒有已刪除紀錄時可以降版並重新升級。
	_, err = provider.DownTo(ctx, beforeCharacterRemovedAt)
	require.NoError(t, err)
	var hasCol bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'identity' AND table_name = 'characters' AND column_name = 'removed_at'
		)`).Scan(&hasCol))
	require.False(t, hasCol)

	_, err = provider.Up(ctx)
	require.NoError(t, err)

	// 已有已刪除紀錄時拒絕降版，且欄位與資料都保留。
	removedID := newID()
	_, err = pool.Exec(ctx, `
		INSERT INTO identity.characters (id, account_id, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, player_code, removed_at)
		VALUES ($1, $2, '已刪除角色', $3, 10, false, $4, $4, $4, NULL, $4)`,
		removedID, memberID, jobClassID, now)
	require.NoError(t, err)

	_, err = provider.DownTo(ctx, beforeCharacterRemovedAt)
	require.Error(t, err)
	require.Contains(t, err.Error(), "仍有已刪除的角色紀錄，無法降版")

	var kept bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT removed_at IS NOT NULL FROM identity.characters WHERE id = $1`, removedID).Scan(&kept))
	require.True(t, kept)

	// 清除後再確認一次可成功降版並升回。
	_, err = pool.Exec(ctx, `DELETE FROM identity.characters WHERE id = $1`, removedID)
	require.NoError(t, err)
	_, err = provider.DownTo(ctx, beforeCharacterRemovedAt)
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)
}
