//go:build integration

// 用途：冪等登記的整合測試（需要真的 PostgreSQL）：確認鍵在業務交易內登記、回滾時一起消失、
// 同一個鍵並發時只有一個交易能執行、回應補寫與保留清除的行為。

package idempotency_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type env struct {
	pool  *db.Pool
	run   *db.Runner
	store *idempotency.Store
	clk   *testkit.Clock
}

func newEnv(t *testing.T) env {
	t.Helper()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	_, err := pool.Exec(context.Background(), `CREATE TABLE platform.effects (n int NOT NULL)`)
	require.NoError(t, err)
	return env{
		pool:  pool,
		run:   db.NewRunner(pool, db.Hooks{Begin: []db.BeginHook{idempotency.BeginHook(clk)}}),
		store: idempotency.NewStore(pool, clk),
		clk:   clk,
	}
}

func newRequest() *idempotency.Request {
	return &idempotency.Request{AccountID: uuid.New(), Key: uuid.New(), Hash: idempotency.HashRequest("POST", "/x", []byte("{}"))}
}

func (e env) effects(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT count(*) FROM platform.effects`).Scan(&n))
	return n
}

func (e env) keyCount(t *testing.T, r *idempotency.Request) int {
	t.Helper()
	var n int
	require.NoError(t, e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM platform.idempotency_keys WHERE account_id = $1 AND idempotency_key = $2`, r.AccountID, r.Key).Scan(&n))
	return n
}

func (e env) business(ctx context.Context, tx db.Tx) error {
	_, err := tx.Exec(ctx, `INSERT INTO platform.effects (n) VALUES (1)`)
	return err
}

func TestBeginHook_WithoutRequestDoesNothing(t *testing.T) {
	e := newEnv(t)
	require.NoError(t, e.run.Run(context.Background(), e.business))
	var n int
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT count(*) FROM platform.idempotency_keys`).Scan(&n))
	require.Zero(t, n)
}

func TestBeginHook_RegistersKeyInTheBusinessTransaction(t *testing.T) {
	e := newEnv(t)
	req := newRequest()
	ctx := idempotency.WithRequest(context.Background(), req)

	require.NoError(t, e.run.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		require.False(t, req.Committed(), "commit 之前不能標記已提交")
		return e.business(ctx, tx)
	}))

	require.True(t, req.Committed())
	require.Equal(t, 1, e.keyCount(t, req))
	require.Equal(t, 1, e.effects(t))
	rec, found, err := e.store.Find(context.Background(), req.AccountID, req.Key)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, req.Hash, rec.RequestHash)
	require.False(t, rec.Completed)
}

func TestBeginHook_RollbackRemovesTheKey(t *testing.T) {
	e := newEnv(t)
	req := newRequest()
	ctx := idempotency.WithRequest(context.Background(), req)
	boom := apperr.Conflict("TEST_BOOM", "業務錯誤")

	err := e.run.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		require.NoError(t, e.business(ctx, tx))
		return boom
	})

	require.ErrorIs(t, err, boom)
	require.False(t, req.Committed())
	require.Zero(t, e.keyCount(t, req))
	require.Zero(t, e.effects(t))

	// 錯誤不快取：同一個鍵之後可以重新執行。
	require.NoError(t, e.run.Run(ctx, e.business))
	require.Equal(t, 1, e.keyCount(t, req))
}

func TestBeginHook_SecondTransactionWithTheSameKeyIsRejected(t *testing.T) {
	e := newEnv(t)
	first := newRequest()
	require.NoError(t, e.run.Run(idempotency.WithRequest(context.Background(), first), e.business))

	second := &idempotency.Request{AccountID: first.AccountID, Key: first.Key, Hash: first.Hash}
	err := e.run.Run(idempotency.WithRequest(context.Background(), second), e.business)

	ae, ok := apperr.As(err)
	require.True(t, ok, "實際錯誤: %v", err)
	require.Equal(t, apperr.CodeRequestInProgress, ae.Code)
	require.False(t, second.Committed())
	require.Equal(t, 1, e.effects(t), "業務只能執行一次")
}

func TestBeginHook_DifferentAccountsMayUseTheSameKey(t *testing.T) {
	e := newEnv(t)
	a, b := newRequest(), newRequest()
	b.Key = a.Key
	require.NoError(t, e.run.Run(idempotency.WithRequest(context.Background(), a), e.business))
	require.NoError(t, e.run.Run(idempotency.WithRequest(context.Background(), b), e.business))
	require.Equal(t, 2, e.effects(t))
}

func TestBeginHook_ConcurrentSameKeyExecutesOnce(t *testing.T) {
	e := newEnv(t)
	base := newRequest()
	started, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		req := &idempotency.Request{AccountID: base.AccountID, Key: base.Key, Hash: base.Hash}
		errs[0] = e.run.Run(idempotency.WithRequest(context.Background(), req), func(ctx context.Context, tx db.Tx) error {
			close(started)
			<-release
			return e.business(ctx, tx)
		})
	}()
	go func() {
		defer wg.Done()
		<-started
		req := &idempotency.Request{AccountID: base.AccountID, Key: base.Key, Hash: base.Hash}
		errs[1] = e.run.Run(idempotency.WithRequest(context.Background(), req), e.business)
	}()
	<-started
	// 第二個請求在登記時會等第一個交易結束；放行後第一個 commit，第二個因唯一鍵衝突被拒絕。
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	wg.Wait()

	require.NoError(t, errs[0])
	ae, ok := apperr.As(errs[1])
	require.True(t, ok, "實際錯誤: %v", errs[1])
	require.Equal(t, apperr.CodeRequestInProgress, ae.Code)
	require.Equal(t, 1, e.effects(t))
}

func TestBeginHook_FirstRollbackLetsTheWaitingRequestRun(t *testing.T) {
	e := newEnv(t)
	base := newRequest()
	started, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	var firstErr, secondErr error

	wg.Add(2)
	go func() {
		defer wg.Done()
		req := &idempotency.Request{AccountID: base.AccountID, Key: base.Key, Hash: base.Hash}
		firstErr = e.run.Run(idempotency.WithRequest(context.Background(), req), func(context.Context, db.Tx) error {
			close(started)
			<-release
			return apperr.Conflict("TEST_BOOM", "業務錯誤")
		})
	}()
	go func() {
		defer wg.Done()
		<-started
		req := &idempotency.Request{AccountID: base.AccountID, Key: base.Key, Hash: base.Hash}
		secondErr = e.run.Run(idempotency.WithRequest(context.Background(), req), e.business)
	}()
	<-started
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	wg.Wait()

	require.Error(t, firstErr)
	require.NoError(t, secondErr)
	require.Equal(t, 1, e.effects(t))
}

func TestStore_FindAndCompleteRoundTrip(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	req := newRequest()

	_, found, err := e.store.Find(ctx, req.AccountID, req.Key)
	require.NoError(t, err)
	require.False(t, found)

	require.NoError(t, e.run.Run(idempotency.WithRequest(ctx, req), e.business))
	resp := idempotency.Response{Status: 201, ContentType: "application/json; charset=utf-8", Body: []byte(`{"id":"p1"}`)}
	require.NoError(t, e.store.Complete(ctx, req.AccountID, req.Key, resp))

	rec, found, err := e.store.Find(ctx, req.AccountID, req.Key)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, rec.Completed)
	require.Equal(t, resp, rec.Response)

	// 已有回應的紀錄不會被覆蓋。
	require.NoError(t, e.store.Complete(ctx, req.AccountID, req.Key, idempotency.Response{Status: 500, ContentType: "text/plain", Body: []byte("x")}))
	rec, _, err = e.store.Find(ctx, req.AccountID, req.Key)
	require.NoError(t, err)
	require.Equal(t, resp, rec.Response)

	// 不合理的狀態碼不能存。
	require.Error(t, e.store.Complete(ctx, uuid.New(), uuid.New(), idempotency.Response{Status: 99}))

	// 空回應內容（例如 204）也能存與重放。
	empty := newRequest()
	require.NoError(t, e.run.Run(idempotency.WithRequest(ctx, empty), e.business))
	require.NoError(t, e.store.Complete(ctx, empty.AccountID, empty.Key, idempotency.Response{Status: 204}))
	rec, _, err = e.store.Find(ctx, empty.AccountID, empty.Key)
	require.NoError(t, err)
	require.True(t, rec.Completed)
	require.Equal(t, 204, rec.Response.Status)
	require.Empty(t, rec.Response.Body)
}

func TestStore_PurgeExpiredRemovesOnlyKeysOlderThan24Hours(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	old, fresh := newRequest(), newRequest()
	require.NoError(t, e.run.Run(idempotency.WithRequest(ctx, old), e.business))
	e.clk.Advance(23 * time.Hour)
	require.NoError(t, e.run.Run(idempotency.WithRequest(ctx, fresh), e.business))

	n, err := e.store.PurgeExpired(ctx)
	require.NoError(t, err)
	require.Zero(t, n, "兩筆都還沒滿 24 小時")

	e.clk.Advance(time.Hour + time.Second)
	n, err = e.store.PurgeExpired(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.Zero(t, e.keyCount(t, old))
	require.Equal(t, 1, e.keyCount(t, fresh))
}
