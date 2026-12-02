//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-server/db/catalog"
	"github.com/tian841224/oneshort-server/internal/catalog/app"
	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/catalog/store"
	"github.com/tian841224/oneshort-server/internal/platform/db"
	"github.com/tian841224/oneshort-server/internal/testkit"
)

func newService(t *testing.T) (*app.Service, *db.Pool) {
	t.Helper()
	pool := testkit.NewDB(t)
	svc := app.NewService(pool, db.NewRunner(pool), store.Store{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return svc, pool
}

// counts from the embedded JSON, so the test follows data changes automatically.
func expected(t *testing.T) (jobs, visibleMaps, enabledBoss, enabledAll int) {
	t.Helper()
	var js []map[string]any
	var ms []struct {
		IsHidden bool `json:"is_hidden"`
	}
	var ts []struct {
		Kind      string `json:"kind"`
		IsEnabled bool   `json:"is_enabled"`
	}
	for name, dst := range map[string]any{"job_classes.json": &js, "maps.json": &ms, "raid_targets.json": &ts} {
		b, err := catalogdata.FS.ReadFile(name)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(b, dst))
	}
	for _, m := range ms {
		if !m.IsHidden {
			visibleMaps++
		}
	}
	for _, x := range ts {
		if x.IsEnabled {
			enabledAll++
			if x.Kind == "BOSS" {
				enabledBoss++
			}
		}
	}
	return len(js), visibleMaps, enabledBoss, enabledAll
}

func TestSeedCatalog_LoadsEmbeddedDataAndIsIdempotent(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	jobs, visibleMaps, enabledBoss, enabledAll := expected(t)

	first, err := svc.SeedCatalog(ctx, catalogdata.FS)
	require.NoError(t, err)
	require.EqualValues(t, jobs, first.JobClasses)

	second, err := svc.SeedCatalog(ctx, catalogdata.FS)
	require.NoError(t, err)
	require.Equal(t, first, second, "re-seeding updates the same rows and adds none")

	maps, err := svc.ListMaps(ctx)
	require.NoError(t, err)
	require.Len(t, maps, visibleMaps)
	require.Equal(t, "01001", maps[0].Code, "maps keep the seed order")

	all, err := svc.ListRaidTargets(ctx, app.ListRaidTargetsInput{})
	require.NoError(t, err)
	require.Len(t, all, enabledAll)

	boss := "BOSS"
	bosses, err := svc.ListRaidTargets(ctx, app.ListRaidTargetsInput{Kind: &boss})
	require.NoError(t, err)
	require.Len(t, bosses, enabledBoss)
	for _, b := range bosses {
		require.Equal(t, "BOSS", b.Kind)
	}

	bad := "RAID"
	_, err = svc.ListRaidTargets(ctx, app.ListRaidTargetsInput{Kind: &bad})
	testkit.RequireCode(t, err, domain.ErrRaidTargetKindInvalid.Code)

	jc, err := svc.ListJobClasses(ctx)
	require.NoError(t, err)
	require.Len(t, jc, jobs)
	require.Equal(t, int16(0), jc[0].ID)
}

func TestSeedCatalog_InvalidSeedChangesNothing(t *testing.T) {
	svc, pool := newService(t)
	ctx := context.Background()
	dup := `[{"id":"6638efdc-b834-5558-8c3e-2a349870f6a4","kind":"BOSS","name":"A","is_enabled":true,"sort_order":1},
	         {"id":"7638efdc-b834-5558-8c3e-2a349870f6a4","kind":"BOSS","name":"A","is_enabled":true,"sort_order":2}]`
	src := fstest.MapFS{
		"job_classes.json":  {Data: []byte(`[{"id":0,"name":"初心者"}]`)},
		"maps.json":         {Data: []byte(`[]`)},
		"raid_targets.json": {Data: []byte(dup)},
	}

	_, err := svc.SeedCatalog(ctx, src)

	testkit.RequireCode(t, err, domain.ErrSeedInvalid.Code)
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM catalog.job_classes`).Scan(&n))
	require.Zero(t, n, "validation runs before the transaction")
}

func TestLookups_FoundAndNotFound(t *testing.T) {
	svc, pool := newService(t)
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

	_, ok, err = svc.FindRaidTarget(ctx, pool, uuid.New())
	require.NoError(t, err)
	require.False(t, ok, "absence is a normal result, not an error")

	m, ok, err := svc.FindMapByName(ctx, pool, "三扇門")
	require.NoError(t, err)
	require.True(t, ok)
	_, ok, err = svc.FindMap(ctx, pool, m.ID)
	require.NoError(t, err)
	require.True(t, ok)

	has, err := svc.HasJobClass(ctx, pool, 100)
	require.NoError(t, err)
	require.True(t, has)
	has, err = svc.HasJobClass(ctx, pool, 9999)
	require.NoError(t, err)
	require.False(t, has)
}
