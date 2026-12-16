//go:build integration

// 用途：驗證示範隊伍對應資料的約束、連帶刪除，以及升降版會保留既有隊伍。

package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func TestDemoPartiesMigration(t *testing.T) {
	pool := partyDB(t)
	ctx := t.Context()
	migrator, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, migrator.Close()) })
	const previous = 20261213160235
	require.NoError(t, migrator.DownTo(ctx, previous))

	var first, second uuid.UUID
	require.NoError(t, inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
		first = mustParty(t, tx, nil)
		second = mustParty(t, tx, nil)
		return tx.Commit(ctx)
	}))
	const insert = `INSERT INTO party.demo_parties (sample, party_id) VALUES ($1,$2)`
	for range 2 {
		require.NoError(t, migrator.Up(ctx))
		_, err = pool.Exec(ctx, insert, "QUICK", first)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, insert, "QUICK", second)
		require.True(t, db.IsUniqueViolation(err, "demo_parties_pk"), "%v", err)
		_, err = pool.Exec(ctx, insert, "SCHEDULED", first)
		require.True(t, db.IsUniqueViolation(err, "demo_parties_party_id_uq"), "%v", err)
		_, err = pool.Exec(ctx, insert, "OTHER", second)
		require.True(t, db.IsCheckViolation(err, "demo_parties_sample_ck"), "%v", err)
		_, err = pool.Exec(ctx, insert, "SCHEDULED", newID())
		require.True(t, db.IsForeignKeyViolation(err, "demo_parties_party_id_fk"), "%v", err)
		require.NoError(t, migrator.DownTo(ctx, previous))
		var retained int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM party.parties
            WHERE id IN ($1,$2) AND to_regclass('party.demo_parties') IS NULL`, first, second).Scan(&retained))
		require.Equal(t, 2, retained)
	}
	require.NoError(t, migrator.Up(ctx))
	_, err = pool.Exec(ctx, insert, "SCHEDULED", second)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM party.parties WHERE id=$1`, second)
	require.NoError(t, err)
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM party.demo_parties`).Scan(&count))
	require.Zero(t, count)
}
