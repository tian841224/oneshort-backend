//go:build integration

// 用途：交易執行器與 migration 的整合測試（需要真的 PostgreSQL），驗證提交、回滾、重試、hook 與巢狀交易檢查。

package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestOpen_TracesQueriesWithinRequestWithoutSQLOrArguments(t *testing.T) {
	pool := testkit.NewDB(t)
	tracer, recorder := testkit.NewTraceRecorder(t)
	ctx, request := tracer.Start(t.Context(), "GET /things/:id")

	var value string
	require.NoError(t, pool.QueryRow(ctx, "SELECT $1::text", "private-value").Scan(&value))
	require.Equal(t, "private-value", value)
	_, err := pool.Exec(ctx, "SELECT 'private-value'::integer")
	require.Error(t, err)
	require.True(t, request.IsRecording())
	request.End()

	spans := recorder.Ended()
	require.Len(t, spans, 3)
	for i, want := range []codes.Code{codes.Unset, codes.Error} {
		s := spans[i]
		require.Equal(t, request.SpanContext().SpanID(), s.Parent().SpanID())
		require.Equal(t, request.SpanContext().TraceID(), s.SpanContext().TraceID())
		require.Equal(t, trace.SpanKindClient, s.SpanKind())
		require.Equal(t, "PostgreSQL", s.Name())
		require.Equal(t, sdktrace.Status{Code: want}, s.Status())
		require.Empty(t, s.Attributes())
		require.Empty(t, s.Events())
	}
}

func TestRun_CommitsOnSuccess(t *testing.T) {
	pool := testkit.NewDB(t)
	r := db.NewRunner(pool, db.Hooks{})
	ctx := context.Background()

	err := r.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Exec(ctx, `CREATE TABLE platform.tx_probe (id int CONSTRAINT tx_probe_pk PRIMARY KEY)`)
		return err
	})

	require.NoError(t, err)
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM platform.tx_probe`).Scan(&n))
}

func TestRun_RollsBackOnError(t *testing.T) {
	pool := testkit.NewDB(t)
	r := db.NewRunner(pool, db.Hooks{})
	ctx := context.Background()
	boom := errors.New("boom")

	err := r.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		if _, err := tx.Exec(ctx, `CREATE TABLE platform.tx_probe (id int)`); err != nil {
			return err
		}
		return boom
	})

	require.ErrorIs(t, err, boom)
	var exists bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('platform.tx_probe') IS NOT NULL`).Scan(&exists))
	require.False(t, exists)
}

func TestRun_RejectsNestedTransaction(t *testing.T) {
	pool := testkit.NewDB(t)
	r := db.NewRunner(pool, db.Hooks{})

	err := r.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return r.Run(ctx, func(context.Context, db.Tx) error { return nil })
	})

	require.ErrorIs(t, err, db.ErrNestedTx)
}

func TestRun_RunsBeginHooksInsideTheTransaction(t *testing.T) {
	pool := testkit.NewDB(t)
	var sawTx bool
	r := db.NewRunner(pool, db.Hooks{Begin: []db.BeginHook{func(ctx context.Context, tx db.Tx) error {
		sawTx = db.InTx(ctx)
		return nil
	}}})

	require.NoError(t, r.Run(context.Background(), func(context.Context, db.Tx) error { return nil }))
	require.True(t, sawTx)
}

func TestRun_RetriesSerializationFailures(t *testing.T) {
	pool := testkit.NewDB(t)
	var reasons []string
	r := db.NewRunner(pool, db.Hooks{OnRetry: func(code string) { reasons = append(reasons, code) }})
	calls := 0

	err := r.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		calls++
		if calls < db.TxMaxAttempts {
			_, err := tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION USING ERRCODE = '40001'; END $$`)
			return err
		}
		return nil
	})

	require.NoError(t, err)
	require.Equal(t, db.TxMaxAttempts, calls)
	require.Equal(t, []string{"40001", "40001"}, reasons)
}

func TestRunReadOnly_RejectsWrites(t *testing.T) {
	pool := testkit.NewDB(t)
	r := db.NewRunner(pool, db.Hooks{})

	err := r.RunReadOnly(context.Background(), func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Exec(ctx, `CREATE TABLE platform.tx_probe (id int)`)
		return err
	})

	require.Error(t, err)
}

func TestIsUniqueViolation_MatchesConstraintName(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `CREATE TABLE platform.tx_probe (id int CONSTRAINT tx_probe_pk PRIMARY KEY)`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO platform.tx_probe VALUES (1)`)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `INSERT INTO platform.tx_probe VALUES (1)`)

	require.True(t, db.IsUniqueViolation(err, "tx_probe_pk"))
	require.True(t, db.IsUniqueViolation(err, ""))
	require.False(t, db.IsUniqueViolation(err, "other_uq"))
}

func TestMigrator_IsUpToDateAfterTemplateClone(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.CheckUpToDate(context.Background()))
	require.Positive(t, m.ExpectedVersion())
}

func TestMigrator_DownAndUpAgain(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	ctx := context.Background()

	require.NoError(t, m.DownTo(ctx, 0))
	require.ErrorIs(t, m.CheckUpToDate(ctx), db.ErrSchemaOutdated)
	require.NoError(t, m.Up(ctx))
	require.NoError(t, m.CheckUpToDate(ctx))
}

func TestRunner_RollbackOnPanic(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `CREATE TABLE platform.tx_panic_probe (id int CONSTRAINT tx_panic_probe_pk PRIMARY KEY)`)
	require.NoError(t, err)

	r := db.NewRunner(pool, db.Hooks{})
	require.Panics(t, func() {
		_ = r.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO platform.tx_panic_probe VALUES (1)`)
			require.NoError(t, err)
			panic("boom")
		})
	})

	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM platform.tx_panic_probe`).Scan(&count))
	require.Zero(t, count, "交易回呼發生 panic 時必須立即回滾")
}

func TestAfterCommit_RunsOnCommitOnlyAndSkipsRollback(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := context.Background()
	r := db.NewRunner(pool, db.Hooks{})

	// 交易外呼叫必須回傳 ErrNotInTx。
	require.ErrorIs(t, db.AfterCommit(ctx, func(context.Context) {}), db.ErrNotInTx)

	// 回滾時不可執行 AfterCommit。
	rolledBackCalled := false
	err := r.Run(ctx, func(txCtx context.Context, _ db.Tx) error {
		require.NoError(t, db.AfterCommit(txCtx, func(context.Context) {
			rolledBackCalled = true
		}))
		return errors.New("force rollback")
	})
	require.Error(t, err)
	require.False(t, rolledBackCalled)

	// 提交成功時依序執行，且執行時的 context 不在交易內。
	var order []int
	var sawInTx bool
	require.NoError(t, r.Run(ctx, func(txCtx context.Context, _ db.Tx) error {
		require.NoError(t, db.AfterCommit(txCtx, func(afterCtx context.Context) {
			sawInTx = db.InTx(afterCtx)
			order = append(order, 1)
		}))
		require.NoError(t, db.AfterCommit(txCtx, func(context.Context) {
			order = append(order, 2)
		}))
		return nil
	}))
	require.False(t, sawInTx)
	require.Equal(t, []int{1, 2}, order)
}

func TestNewRunnerWithTimeout_AppliesCustomTransactionTimeout(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := context.Background()
	sleep := func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Exec(ctx, `SELECT pg_sleep(0.5)`)
		return err
	}

	err := db.NewRunnerWithTimeout(pool, db.Hooks{}, 100*time.Millisecond).Run(ctx, sleep)
	require.ErrorIs(t, err, context.DeadlineExceeded, "超過自訂逾時的交易必須因逾時被中止")

	require.NoError(t, db.NewRunnerWithTimeout(pool, db.Hooks{}, 3*time.Second).Run(ctx, sleep))
}

func TestNewRunnerWithTimeout_NonPositiveFallsBackToDefault(t *testing.T) {
	pool := testkit.NewDB(t)

	for _, timeout := range []time.Duration{0, -time.Second} {
		err := db.NewRunnerWithTimeout(pool, db.Hooks{}, timeout).Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Exec(ctx, `SELECT 1`)
			return err
		})
		require.NoError(t, err, "timeout=%s 應退回預設逾時而不是立即逾時", timeout)
	}
}
