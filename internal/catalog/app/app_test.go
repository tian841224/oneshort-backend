// 用途：catalog app 的單元測試（不需要資料庫，用假的 store）：
// 驗證 repo 內的參照資料 JSON 能通過檢查、錯誤資料不會開交易、不合法的目標種類會被擋下。

package app_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog/app"
	"github.com/tian841224/oneshort-backend/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-backend/internal/catalog/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// fakeStore 只實作測試用到的方法；呼叫到其他方法會 panic（嵌入的介面是 nil）。
type fakeStore struct {
	ports.Store
	seeded *domain.Seed
}

func (f *fakeStore) UpsertSeed(_ context.Context, _ db.Tx, s domain.Seed) (ports.SeedCounts, error) {
	f.seeded = &s
	return ports.SeedCounts{JobClasses: int64(len(s.JobClasses)), Maps: int64(len(s.Maps)), RaidTargets: int64(len(s.RaidTargets))}, nil
}

// fakeTx 不連資料庫，直接執行 callback 並記錄呼叫次數。
type fakeTx struct{ runs int }

func (f *fakeTx) Run(ctx context.Context, fn db.TxFunc) error {
	f.runs++
	return fn(ctx, nil)
}

func (f *fakeTx) RunReadOnly(ctx context.Context, fn db.TxFunc) error { return f.Run(ctx, fn) }

func newService() (*app.Service, *fakeStore, *fakeTx) {
	st, tx := &fakeStore{}, &fakeTx{}
	return app.NewService(nil, tx, st, slog.New(slog.NewTextHandler(io.Discard, nil))), st, tx
}

func TestSeedCatalog_EmbeddedDataIsValid(t *testing.T) {
	svc, st, tx := newService()

	n, err := svc.SeedCatalog(context.Background(), catalogdata.FS)

	require.NoError(t, err)
	require.Equal(t, 1, tx.runs, "整份資料在同一個交易內寫入")
	// 數量要和 docs/catalog/ 的清單一致；改清單時一起改這裡
	require.Equal(t, ports.SeedCounts{JobClasses: 48, Maps: 828, RaidTargets: 17}, n)
	require.Equal(t, int32(1001), st.seeded.Maps[0].ID)
}

func TestSeedCatalog_InvalidDataNeverOpensATransaction(t *testing.T) {
	svc, st, tx := newService()
	src := fstest.MapFS{
		"job_classes.json":  {Data: []byte(`[{"id":0,"name":"初心者"},{"id":0,"name":"劍士"}]`)},
		"maps.json":         {Data: []byte(`[]`)},
		"raid_targets.json": {Data: []byte(`[]`)},
	}

	_, err := svc.SeedCatalog(context.Background(), src)

	testkit.RequireCode(t, err, domain.ErrSeedInvalid.Code)
	require.Zero(t, tx.runs)
	require.Nil(t, st.seeded)
}

func TestSeedCatalog_MissingFileIsInvalid(t *testing.T) {
	svc, _, tx := newService()

	_, err := svc.SeedCatalog(context.Background(), fstest.MapFS{})

	testkit.RequireCode(t, err, domain.ErrSeedInvalid.Code)
	require.Zero(t, tx.runs)
}

func TestListRaidTargets_RejectsUnknownKind(t *testing.T) {
	svc, _, _ := newService()
	bad := "RAID"

	_, err := svc.ListRaidTargets(context.Background(), app.ListRaidTargetsInput{Kind: &bad})

	testkit.RequireCode(t, err, domain.ErrRaidTargetKindInvalid.Code)
}
