-- 用途：清除過期訪客帳號前，避免連帶刪除仍可讀取的留言。
-- name: HasRecentGuestMessages :one
SELECT EXISTS (
    SELECT 1
    FROM identity.character_profiles_v AS c
    JOIN messaging.chat_messages AS m ON m.sender_character_id = c.id
    WHERE c.account_id = sqlc.arg(account_id)
      AND m.channel_type IN ('LOBBY', 'PARTY')
      AND m.created_at > sqlc.arg(cutoff)::timestamptz
)::boolean;
