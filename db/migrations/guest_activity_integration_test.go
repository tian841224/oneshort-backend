//go:build integration

// 用途：驗證過期訪客的待清理隊伍涵蓋升版前的紀錄且排除會員。
package migrations_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func TestGuestActivityMigration(t *testing.T) {
	pool := partyDB(t)
	ctx := t.Context()
	migrator, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, migrator.Close()) })
	const previous = 20261213160235
	require.NoError(t, migrator.DownTo(ctx, previous))
	var guest uuid.UUID
	var parties []uuid.UUID
	err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		guest = f.guest
		mustExec(t, tx, `UPDATE identity.accounts SET guest_expired_at=$1 WHERE id=$2`, now, guest)
		for range 4 {
			parties = append(parties, mustParty(t, tx, nil))
		}
		for i, player := range []struct{ account, character uuid.UUID }{{guest, f.guestChar}, {f.member, f.memberChar}} {
			slot := newID()
			cols := slotCols(slot, parties[0], i+1, nil)
			delete(cols, "is_open")
			require.NoError(t, insertRow(tx, "party.party_slots", cols))
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), parties[0], slot, player.character, nil)))
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), parties[1], player.character, nil)))
			mustExec(t, tx, `INSERT INTO party.party_visitors(party_id,character_id,password_verified,entered_at) VALUES ($1,$2,true,$3)`, parties[2], player.character, now)
			mustExec(t, tx, `INSERT INTO party.party_password_grants(party_id,account_id,granted_at,expires_at) VALUES ($1,$2,$3,$4)`, parties[3], player.account, now, now.Add(24*time.Hour))
		}
		require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), mustParty(t, tx, nil), f.guestChar, map[string]any{"status": "REJECTED", "decided_at": now})))
		return tx.Commit(ctx)
	})
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, migrator.Up(ctx))
		var found []uuid.UUID
		var others int
		require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(party_id),count(*) FILTER (WHERE account_id<>$1) FROM party.guest_activity_v`, guest).Scan(&found, &others))
		require.ElementsMatch(t, parties, found)
		require.Zero(t, others)
		require.NoError(t, migrator.DownTo(ctx, previous))
		var removed bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('party.guest_activity_v') IS NULL`).Scan(&removed))
		require.True(t, removed)
	}
}
