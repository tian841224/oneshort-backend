//go:build integration

// 用途：驗證聊天可見範圍、離隊人數約束，以及升降版時既有訊息和席位的處理。
package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func TestPartyChatMigration(t *testing.T) {
	pool := partyDB(t)
	ctx := t.Context()
	migrator, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, migrator.Close()) })
	const previous = 20261213093930
	require.NoError(t, migrator.DownTo(ctx, previous))
	var id uuid.UUID
	var last int64
	err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		id = mustParty(t, tx, nil)
		slot := newID()
		cols := slotCols(slot, id, 1, nil)
		delete(cols, "is_open")
		require.NoError(t, insertRow(tx, "party.party_slots", cols))
		require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), id, slot, f.memberChar, nil)))
		require.NoError(t, tx.QueryRow(ctx, `INSERT INTO messaging.chat_messages
     (channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
     VALUES ('PARTY',$1,$2,$3,'既有訊息',$4) RETURNING id`, id, f.memberChar, newID(), now).Scan(&last))
		return tx.Commit(ctx)
	})
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, migrator.Up(ctx))
		var boundary, message int64
		var count *int16
		require.NoError(t, pool.QueryRow(ctx, `SELECT m.chat_after_id, m.member_count_at_leave, a.message_id
    FROM party.party_members m JOIN messaging.party_chat_activity_v a ON a.party_id=m.party_id WHERE m.party_id=$1`, id).Scan(&boundary, &count, &message))
		require.Nil(t, count)
		require.Equal(t, last, boundary)
		require.Equal(t, last, message)
		_, err = pool.Exec(ctx, `UPDATE party.party_members SET chat_after_id=-1 WHERE party_id=$1`, id)
		require.True(t, db.IsCheckViolation(err, "party_members_chat_after_id_ck"), "實際錯誤 %v", err)
		require.NoError(t, migrator.DownTo(ctx, previous))
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages WHERE channel_id=$1 AND body='既有訊息'`, id).Scan(&n))
		require.Equal(t, 1, n)
	}
}
