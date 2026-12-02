//go:build integration

package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-server/internal/platform/db"
	"github.com/tian841224/oneshort-server/internal/testkit"
)

func TestRun_CommitsOnSuccess(t *testing.T) {
	pool := testkit.NewDB(t)
	r := db.NewRunner(pool)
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
	r := db.NewRunner(pool)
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
	r := db.NewRunner(pool)

	err := r.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return r.Run(ctx, func(context.Context, db.Tx) error { return nil })
	})

	require.ErrorIs(t, err, db.ErrNestedTx)
}

func TestRun_RunsBeginHooksInsideTheTransaction(t *testing.T) {
	pool := testkit.NewDB(t)
	var sawTx bool
	r := db.NewRunner(pool, func(ctx context.Context, tx db.Tx) error {
		sawTx = db.InTx(ctx)
		return nil
	})

	require.NoError(t, r.Run(context.Background(), func(context.Context, db.Tx) error { return nil }))
	require.True(t, sawTx)
}

func TestRunReadOnly_RejectsWrites(t *testing.T) {
	pool := testkit.NewDB(t)
	r := db.NewRunner(pool)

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
