//go:build integration

// 用途：catalog 的整合測試（需要真的 PostgreSQL，執行 `make test-integration`）：
// 驗證 seed 冪等、資料改了會更新、不合法資料不寫入、查詢順序與篩選，以及給其他模組用的查詢。

package catalog_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newModule(t *testing.T) (*catalog.Module, *db.Pool) {
	t.Helper()
	pool := testkit.NewDB(t)
	m := catalog.New(catalog.Deps{Pool: pool, Tx: db.NewRunner(pool, db.Hooks{}), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return m, pool
}

// seeded 建立模組並寫入 repo 內的參照資料。
func seeded(t *testing.T) (*catalog.Module, *db.Pool) {
	t.Helper()
	m, pool := newModule(t)
	s, err := catalogdata.Load()
	require.NoError(t, err)
	_, err = m.SeedCatalog(context.Background(), s)
	require.NoError(t, err)
	return m, pool
}

func TestSeedCatalog_IsIdempotent(t *testing.T) {
	m, _ := newModule(t)
	ctx := context.Background()
	s, err := catalogdata.Load()
	require.NoError(t, err)

	first, err := m.SeedCatalog(ctx, s)
	require.NoError(t, err)
	require.Equal(t, catalog.SeedCounts{JobClasses: 48, Maps: 828, RaidTargets: 17}, first)

	second, err := m.SeedCatalog(ctx, s)
	require.NoError(t, err)
	require.Equal(t, catalog.SeedCounts{}, second, "資料沒變時重跑不會改到任何列")
}

func TestSeedCatalog_UpdatesChangedRowsAndKeepsRemovedOnes(t *testing.T) {
	m, pool := seeded(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `UPDATE catalog.job_classes SET name = '舊名稱' WHERE id = 112`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO catalog.job_classes (id, name) VALUES (9999, '已移除')`)
	require.NoError(t, err)
	s, err := catalogdata.Load()
	require.NoError(t, err)

	n, err := m.SeedCatalog(ctx, s)

	require.NoError(t, err)
	require.Equal(t, catalog.SeedCounts{JobClasses: 1}, n)
	var name string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name FROM catalog.job_classes WHERE id = 112`).Scan(&name))
	require.Equal(t, "英雄", name)
	var kept bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog.job_classes WHERE id = 9999)`).Scan(&kept))
	require.True(t, kept, "seed 從不刪除資料")
}

func TestSeedCatalog_InvalidDataWritesNothing(t *testing.T) {
	m, pool := newModule(t)
	ctx := context.Background()
	s := catalog.Seed{JobClasses: []catalog.JobClass{{ID: 0, Name: "初心者"}, {ID: 0, Name: "劍士"}}}

	n, err := m.SeedCatalog(ctx, s)

	testkit.RequireCode(t, err, catalog.ErrSeedInvalid.Code)
	require.Equal(t, catalog.SeedCounts{}, n)
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM catalog.job_classes`).Scan(&count))
	require.Zero(t, count, "任何一筆不合法時整份不寫")
}

func TestListQueries_OrderAndFilter(t *testing.T) {
	m, pool := seeded(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `UPDATE catalog.raid_targets SET is_enabled = false WHERE name = '職業任務'`)
	require.NoError(t, err)

	maps, err := m.ListMaps(ctx)
	require.NoError(t, err)
	require.Len(t, maps, 828)
	first := maps[0]
	require.Equal(t, []any{int32(1001), "01001", "楓之島", "大菇菇"}, []any{first.ID, first.Code, first.Region, first.Name})
	require.Equal(t, "隱藏地圖", maps[len(maps)-1].Region, "隱藏地圖照常列出，排在最後")

	all, err := m.ListRaidTargets(ctx, nil)
	require.NoError(t, err)
	require.Len(t, all, 16, "停用的目標不列出")
	require.Equal(t, "拉圖斯", all[0].Name)
	require.Equal(t, catalog.RaidTargetGroup, all[len(all)-1].Kind)

	group := catalog.RaidTargetGroup
	groups, err := m.ListRaidTargets(ctx, &group)
	require.NoError(t, err)
	require.Len(t, groups, 7)
	for _, g := range groups {
		require.Equal(t, catalog.RaidTargetGroup, g.Kind)
	}

	bad := catalog.RaidTargetKind("RAID")
	_, err = m.ListRaidTargets(ctx, &bad)
	testkit.RequireCode(t, err, catalog.ErrRaidTargetKindInvalid.Code)

	jobs, err := m.ListJobClasses(ctx, pool)
	require.NoError(t, err)
	require.Len(t, jobs, 48)
	require.Equal(t, catalog.JobClass{ID: 0, Name: "初心者"}, jobs[0])
	require.Equal(t, catalog.JobClass{ID: 1500, Name: "閃雷悍將"}, jobs[len(jobs)-1])
}

func TestListJobClasses_UsesCallerTransaction(t *testing.T) {
	m, pool := seeded(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, `INSERT INTO catalog.job_classes (id, name) VALUES (9999, '交易內職業')`)
	require.NoError(t, err)
	extra := catalog.JobClass{ID: 9999, Name: "交易內職業"}
	inside, err := m.ListJobClasses(ctx, tx)
	require.NoError(t, err)
	require.Contains(t, inside, extra)
	cancel()
	require.NoError(t, testkit.Rollback(tx))
	outside, err := m.ListJobClasses(t.Context(), pool)
	require.NoError(t, err)
	require.NotContains(t, outside, extra)
}

func TestLookups_FoundAndNotFound(t *testing.T) {
	m, pool := seeded(t)
	ctx := context.Background()

	target, ok, err := m.FindRaidTargetByName(ctx, pool, "殘暴炎魔")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, catalog.RaidTargetBoss, target.Kind)
	byID, ok, err := m.FindRaidTarget(ctx, pool, target.ID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, target, byID)
	_, ok, err = m.FindRaidTarget(ctx, pool, uuid.MustParse("00000000-0000-7000-8000-000000000001"))
	require.NoError(t, err)
	require.False(t, ok, "查不到是正常結果，不是錯誤")

	// 「第一練武場」同時在耶雷弗（23）與隱藏地圖（99），取顯示順序最前面的
	mp, ok, err := m.FindMapByName(ctx, pool, "第一練武場")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "耶雷弗", mp.Region)
	byMapID, ok, err := m.FindMap(ctx, pool, mp.ID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, mp, byMapID)
	_, ok, err = m.FindMap(ctx, pool, 1)
	require.NoError(t, err)
	require.False(t, ok)

	has, err := m.HasJobClass(ctx, pool, 1100)
	require.NoError(t, err)
	require.True(t, has)
	has, err = m.HasJobClass(ctx, pool, 101) // 舊編號，新資料已不用
	require.NoError(t, err)
	require.False(t, has)
}
