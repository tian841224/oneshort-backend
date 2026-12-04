//go:build integration

// 用途：catalog app 的整合測試（需要真的 PostgreSQL，執行 `make test-integration`）：
// 驗證 seed 冪等、資料改了會更新、查詢順序與篩選，以及給其他模組用的查詢。

package app_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog/app"
	"github.com/tian841224/oneshort-backend/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-backend/internal/catalog/domain"
	"github.com/tian841224/oneshort-backend/internal/catalog/store"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newDBService(t *testing.T) (*app.Service, *db.Pool) {
	t.Helper()
	pool := testkit.NewDB(t)
	svc := app.NewService(pool, db.NewRunner(pool, db.Hooks{}), store.Store{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return svc, pool
}

func TestSeedCatalog_IsIdempotent(t *testing.T) {
	svc, _ := newDBService(t)
	ctx := context.Background()

	first, err := svc.SeedCatalog(ctx, catalogdata.FS)
	require.NoError(t, err)
	require.Equal(t, ports.SeedCounts{JobClasses: 48, Maps: 828, RaidTargets: 17}, first)

	second, err := svc.SeedCatalog(ctx, catalogdata.FS)
	require.NoError(t, err)
	require.Equal(t, ports.SeedCounts{}, second, "資料沒變時重跑不會改到任何列")
}

func TestSeedCatalog_UpdatesChangedRowsAndKeepsRemovedOnes(t *testing.T) {
	svc, pool := newDBService(t)
	ctx := context.Background()
	_, err := svc.SeedCatalog(ctx, catalogdata.FS)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE catalog.job_classes SET name = '舊名稱' WHERE id = 112`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO catalog.job_classes (id, name) VALUES (9999, '已移除')`)
	require.NoError(t, err)

	n, err := svc.SeedCatalog(ctx, catalogdata.FS)

	require.NoError(t, err)
	require.Equal(t, ports.SeedCounts{JobClasses: 1}, n)
	var name string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name FROM catalog.job_classes WHERE id = 112`).Scan(&name))
	require.Equal(t, "英雄", name)
	var kept bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog.job_classes WHERE id = 9999)`).Scan(&kept))
	require.True(t, kept, "seed 從不刪除資料")
}

func TestListQueries_OrderAndFilter(t *testing.T) {
	svc, pool := newDBService(t)
	ctx := context.Background()
	_, err := svc.SeedCatalog(ctx, catalogdata.FS)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE catalog.raid_targets SET is_enabled = false WHERE name = '職業任務'`)
	require.NoError(t, err)

	maps, err := svc.ListMaps(ctx)
	require.NoError(t, err)
	require.Len(t, maps, 828)
	require.Equal(t, app.MapView{ID: 1001, Code: "01001", Region: "楓之島", Name: "大菇菇"}, maps[0])
	require.Equal(t, "隱藏地圖", maps[len(maps)-1].Region, "隱藏地圖照常列出，排在最後")

	all, err := svc.ListRaidTargets(ctx, app.ListRaidTargetsInput{})
	require.NoError(t, err)
	require.Len(t, all, 16, "停用的目標不列出")
	require.Equal(t, "拉圖斯", all[0].Name)
	require.Equal(t, "GROUP", all[len(all)-1].Kind)

	group := "GROUP"
	groups, err := svc.ListRaidTargets(ctx, app.ListRaidTargetsInput{Kind: &group})
	require.NoError(t, err)
	require.Len(t, groups, 7)
	for _, g := range groups {
		require.Equal(t, "GROUP", g.Kind)
	}

	jobs, err := svc.ListJobClasses(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 48)
	require.Equal(t, app.JobClassView{ID: 0, Name: "初心者"}, jobs[0])
	require.Equal(t, app.JobClassView{ID: 1500, Name: "閃雷悍將"}, jobs[len(jobs)-1])
}

func TestLookups_FoundAndNotFound(t *testing.T) {
	svc, pool := newDBService(t)
	ctx := context.Background()
	_, err := svc.SeedCatalog(ctx, catalogdata.FS)
	require.NoError(t, err)

	target, ok, err := svc.FindRaidTargetByName(ctx, pool, "殘暴炎魔")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, domain.RaidTargetBoss, target.Kind)
	byID, ok, err := svc.FindRaidTarget(ctx, pool, target.ID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, target, byID)
	_, ok, err = svc.FindRaidTarget(ctx, pool, uuid.MustParse("00000000-0000-7000-8000-000000000001"))
	require.NoError(t, err)
	require.False(t, ok, "查不到是正常結果，不是錯誤")

	// 「第一練武場」同時在耶雷弗（23）與隱藏地圖（99），取顯示順序最前面的
	m, ok, err := svc.FindMapByName(ctx, pool, "第一練武場")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "耶雷弗", m.Region)
	byMapID, ok, err := svc.FindMap(ctx, pool, m.ID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, m, byMapID)
	_, ok, err = svc.FindMap(ctx, pool, 1)
	require.NoError(t, err)
	require.False(t, ok)

	has, err := svc.HasJobClass(ctx, pool, 1100)
	require.NoError(t, err)
	require.True(t, has)
	has, err = svc.HasJobClass(ctx, pool, 101) // 舊編號，新資料已不用
	require.NoError(t, err)
	require.False(t, has)
}
