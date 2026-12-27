//go:build integration

// 用途：驗證通知、聊天的資料庫約束、外鍵行為與升降版的資料保留。

package migrations_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func TestMessagingSchema_RejectsInvalidRowsAndCascades(t *testing.T) {
	pool := identityDB(t)

	type check func(error, string) bool
	cases := []struct {
		name       string
		constraint string
		is         check
		run        func(tx pgx.Tx, f fixture) error
	}{
		{"通知類型不能是單段名稱", "notifications_type_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `INSERT INTO messaging.notifications (id, account_id, type, data, created_at) VALUES ($1, $2, 'invalid', '{}', $3)`,
				newID(), f.member, now)
		}},
		{"通知類型不能包含兩層點號", "notifications_type_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `INSERT INTO messaging.notifications (id, account_id, type, data, created_at) VALUES ($1, $2, 'guild.join_request.reviewed', '{}', $3)`,
				newID(), f.member, now)
		}},
		{"通知類型不能含大寫字母", "notifications_type_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `INSERT INTO messaging.notifications (id, account_id, type, data, created_at) VALUES ($1, $2, 'party.Closed', '{}', $3)`,
				newID(), f.member, now)
		}},
		{"通知 data 必須為 JSON 物件", "notifications_data_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `INSERT INTO messaging.notifications (id, account_id, type, data, created_at) VALUES ($1, $2, 'party.closed', '[1,2]', $3)`,
				newID(), f.member, now)
		}},
		{"通知收件帳號必須存在", "notifications_account_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, _ fixture) error {
			return exec(tx, `INSERT INTO messaging.notifications (id, account_id, type, data, created_at) VALUES ($1, $2, 'party.closed', '{}', $3)`,
				newID(), newID(), now)
		}},
		{"觸發者角色必須存在", "notifications_actor_character_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `INSERT INTO messaging.notifications (id, account_id, type, data, actor_character_id, created_at) VALUES ($1, $2, 'party.member_joined', '{}', $3, $4)`,
				newID(), f.member, newID(), now)
		}},
		{"偏好設定帳號必須存在", "notification_preferences_account_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, _ fixture) error {
			return exec(tx, `INSERT INTO messaging.notification_preferences (account_id, updated_at) VALUES ($1, $2)`,
				newID(), now)
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, f fixture) error { return tc.run(tx, f) })
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反約束 %s，實際錯誤: %v", tc.constraint, err)
		})
	}

	t.Run("刪除帳號時連帶刪除通知與偏好，刪除觸發者角色時設為 NULL", func(t *testing.T) {
		ctx := context.Background()
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			notifFromGuest := newID()
			mustExec(t, tx, `INSERT INTO messaging.notifications (id, account_id, type, data, actor_character_id, created_at) VALUES ($1, $2, 'party.member_joined', '{}', $3, $4)`,
				notifFromGuest, f.member, f.guestChar, now)
			mustExec(t, tx, `INSERT INTO messaging.notifications (id, account_id, type, data, created_at) VALUES ($1, $2, 'party.closed', '{}', $3)`,
				newID(), f.guest, now)
			mustExec(t, tx, `INSERT INTO messaging.notification_preferences (account_id, updated_at) VALUES ($1, $2)`,
				f.guest, now)

			// 刪除訪客帳號後，訪客通知與偏好應級聯刪除，會員通知的 actor_character_id 應變 NULL。
			mustExec(t, tx, `DELETE FROM identity.accounts WHERE id = $1`, f.guest)

			var guestNotifCount int
			require.NoError(t, tx.QueryRow(ctx, `SELECT COUNT(*) FROM messaging.notifications WHERE account_id = $1`, f.guest).Scan(&guestNotifCount))
			require.Equal(t, 0, guestNotifCount)

			var guestPrefCount int
			require.NoError(t, tx.QueryRow(ctx, `SELECT COUNT(*) FROM messaging.notification_preferences WHERE account_id = $1`, f.guest).Scan(&guestPrefCount))
			require.Equal(t, 0, guestPrefCount)

			var actorID *uuid.UUID
			require.NoError(t, tx.QueryRow(ctx, `SELECT actor_character_id FROM messaging.notifications WHERE id = $1`, notifFromGuest).Scan(&actorID))
			require.Nil(t, actorID)
			return nil
		})
		require.NoError(t, err)
	})
}

func TestMessagingSchema_ValidatesLobbyBody(t *testing.T) {
	pool := identityDB(t)
	const insert = `INSERT INTO messaging.chat_messages
		(channel_type, sender_character_id, client_msg_id, body, created_at)
		VALUES ('LOBBY', $1, $2, $3, $4) RETURNING body`

	for _, body := range []string{"", "\t\u00a0\u2003\u3000", strings.Repeat("字", 2001)} {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			var saved string
			return tx.QueryRow(t.Context(), insert, f.guestChar, newID(), body, now).Scan(&saved)
		})
		require.True(t, db.IsCheckViolation(err, "chat_messages_body_ck"), "實際錯誤：%v", err)
	}

	valid := "\u3000" + strings.Repeat("字", 2000) + "\u0085"
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		var saved string
		err := tx.QueryRow(t.Context(), insert, f.guestChar, newID(), valid, now).Scan(&saved)
		if err == nil {
			require.Equal(t, valid, saved)
		}
		return err
	})
	require.NoError(t, err)
}

func TestMessagingSchema_ChatClientIDIsGlobal(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		key := newID()
		const insert = `INSERT INTO messaging.chat_messages
			(channel_type, sender_character_id, client_msg_id, body, created_at)
			VALUES ('LOBBY', $1, $2, '訊息', $3)`
		mustExec(t, tx, insert, f.guestChar, key, now)
		return exec(tx, insert, f.memberChar, key, now)
	})
	require.True(t, db.IsUniqueViolation(err, "chat_messages_client_msg_uq"), "實際錯誤：%v", err)
}

func TestGuildChatMigration(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	migrator, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, migrator.Close()) })
	const beforeGuildChat = 20261214115144
	require.NoError(t, migrator.DownTo(ctx, beforeGuildChat))
	guildID, key := newID(), newID()
	var sender uuid.UUID
	require.NoError(t, inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		sender = f.memberChar
		mustExec(t, tx, `INSERT INTO messaging.chat_messages
			(channel_type, channel_id, sender_character_id, client_msg_id, body_html, created_at)
			VALUES ('GUILD', $1, $2, $3, '<p class="old">保留舊訊息</p>', $4)`, guildID, sender, key, now)
		return tx.Commit(ctx)
	}))
	require.NoError(t, migrator.Up(ctx))
	checkLegacy := func() {
		t.Helper()
		var body string
		var hash []byte
		require.NoError(t, pool.QueryRow(ctx, `SELECT body_html, body_html_sha256 FROM messaging.chat_messages
			WHERE client_msg_id = $1 AND channel_id = $2 AND sender_character_id = $3 AND created_at = $4`,
			key, guildID, sender, now).Scan(&body, &hash))
		require.Equal(t, `<p class="old">保留舊訊息</p>`, body)
		require.Nil(t, hash)
	}
	checkLegacy()
	insert := func(hash []byte) error {
		_, err := pool.Exec(ctx, `INSERT INTO messaging.chat_messages
			(channel_type, channel_id, sender_character_id, client_msg_id, body_html, body_html_sha256, created_at)
			VALUES ('GUILD', $1, $2, $3, '新訊息', $4, $5)`, guildID, sender, newID(), hash, now)
		return err
	}
	for _, hash := range [][]byte{nil, make([]byte, 31), make([]byte, 33)} {
		err := insert(hash)
		require.True(t, db.IsCheckViolation(err, "chat_messages_body_html_sha256_ck"), "%v", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO messaging.chat_messages
		(channel_type, sender_character_id, client_msg_id, body, body_html_sha256, created_at)
		VALUES ('LOBBY', $1, $2, '大廳', $3, $4)`, sender, newID(), token(1), now)
	require.True(t, db.IsCheckViolation(err, "chat_messages_body_html_sha256_ck"), "%v", err)
	require.NoError(t, insert(token(1)))
	require.NoError(t, migrator.DownTo(ctx, beforeGuildChat))
	require.NoError(t, migrator.Up(ctx))
	checkLegacy()
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages
		WHERE body_html = '新訊息' AND body_html_sha256 IS NULL`).Scan(&count))
	require.Equal(t, 1, count)
}

// chatMentionPreviousVersion 是聊天 tag 對象 migration 之前的版本。
const chatMentionPreviousVersion = 20261225083000

func TestChatMentionMigration(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	migrator, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, migrator.Close()) })
	require.NoError(t, migrator.DownTo(ctx, chatMentionPreviousVersion))
	var sender, target uuid.UUID
	require.NoError(t, inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		sender, target = f.memberChar, f.guestChar
		mustExec(t, tx, `INSERT INTO messaging.chat_messages
			(channel_type, sender_character_id, client_msg_id, body, created_at)
			VALUES ('LOBBY', $1, $2, '既有訊息', $3)`, sender, newID(), now)
		return tx.Commit(ctx)
	}))
	require.NoError(t, migrator.Up(ctx))
	mention := func(channel string, channelID *uuid.UUID, target uuid.UUID, body, html *string, hash []byte) error {
		_, err := pool.Exec(ctx, `INSERT INTO messaging.chat_messages
			(channel_type, channel_id, sender_character_id, client_msg_id, body, body_html, body_html_sha256, mention_character_id, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, channel, channelID, sender, newID(), body, html, hash, target, now)
		return err
	}
	text, roomID := "新訊息", newID()
	require.NoError(t, mention("LOBBY", nil, target, &text, nil, nil))
	require.NoError(t, mention("PARTY", &roomID, target, &text, nil, nil))
	err = mention("DIRECT", &roomID, target, &text, nil, nil)
	require.True(t, db.IsCheckViolation(err, "chat_messages_mention_ck"), "%v", err)
	err = mention("GUILD", &roomID, target, nil, &text, token(1))
	require.True(t, db.IsCheckViolation(err, "chat_messages_mention_ck"), "%v", err)
	err = mention("LOBBY", nil, newID(), &text, nil, nil)
	require.True(t, db.IsForeignKeyViolation(err, "chat_messages_mention_character_id_fk"), "%v", err)

	count := func(where string) (n int) {
		t.Helper()
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages WHERE `+where).Scan(&n))
		return n
	}
	require.Equal(t, 2, count("mention_character_id IS NOT NULL"))
	require.Equal(t, 1, count("body = '既有訊息' AND mention_character_id IS NULL"))
	// 角色清除後只移除 tag 對象，別人的訊息要留著。
	_, err = pool.Exec(ctx, `DELETE FROM identity.accounts WHERE kind = 'GUEST'`)
	require.NoError(t, err)
	require.Equal(t, 2, count("body = '新訊息' AND mention_character_id IS NULL"))

	require.NoError(t, mention("LOBBY", nil, sender, &text, nil, nil))
	require.NoError(t, migrator.DownTo(ctx, chatMentionPreviousVersion))
	require.Equal(t, 4, count("true"))
	require.NoError(t, migrator.Up(ctx))
	require.Equal(t, 4, count("mention_character_id IS NULL"))
}

// chatClientIDPreviousVersion 是全域聊天識別碼 migration（20261207141529）之前的版本。
const chatClientIDPreviousVersion = 20261207113000

func TestChatClientIDMigration(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(map[bool]string{false: "往返保留訊息", true: "重複鍵原子失敗"}[duplicate], func(t *testing.T) {
			pool := identityDB(t)
			ctx := t.Context()
			migrator, err := db.NewMigrator(pool)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, migrator.Close()) })
			require.NoError(t, migrator.DownTo(ctx, chatClientIDPreviousVersion))
			previous, err := migrator.CurrentVersion(ctx)
			require.NoError(t, err)
			key := newID()
			var sender uuid.UUID
			err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				sender = f.memberChar
				otherKey := newID()
				if duplicate {
					otherKey = key
				}
				mustExec(t, tx, `INSERT INTO messaging.chat_messages
					(channel_type, sender_character_id, client_msg_id, body, created_at)
					VALUES ('LOBBY', $1, $2, '訪客訊息', $3), ('LOBBY', $4, $5, '會員訊息', $3)`,
					f.guestChar, key, now, f.memberChar, otherKey)
				return tx.Commit(ctx)
			})
			require.NoError(t, err)
			err = migrator.Up(ctx)
			if duplicate {
				require.Error(t, err)
				current, versionErr := migrator.CurrentVersion(ctx)
				require.NoError(t, versionErr)
				require.Equal(t, previous, current)
				var original bool
				require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_constraint
					WHERE conrelid = 'messaging.chat_messages'::regclass AND conname = 'chat_messages_sender_client_msg_uq')`).Scan(&original))
				require.True(t, original)
			} else {
				require.NoError(t, err)
				_, err = pool.Exec(ctx, `UPDATE messaging.chat_messages SET sender_character_id = $1 WHERE client_msg_id = $2`, sender, key)
				require.NoError(t, err)
				require.NoError(t, migrator.DownTo(ctx, chatClientIDPreviousVersion))
				require.NoError(t, migrator.Up(ctx))
			}
			var count int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM messaging.chat_messages WHERE body IN ('訪客訊息', '會員訊息') AND created_at = $1`, now).Scan(&count))
			require.Equal(t, 2, count)
		})
	}
}
