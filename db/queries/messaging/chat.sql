-- 用途：寫入大廳訊息、查詢歷史與分批清理過期資料。

-- name: InsertLobbyMessage :one
INSERT INTO messaging.chat_messages (channel_type, sender_character_id, client_msg_id, body, created_at)
VALUES ('LOBBY', sqlc.arg(sender_character_id), sqlc.arg(client_msg_id), sqlc.arg(body), sqlc.arg(created_at))
ON CONFLICT ON CONSTRAINT chat_messages_client_msg_uq DO NOTHING
RETURNING id, created_at;

-- name: FindLobbyMessageByClientID :one
SELECT id, created_at
FROM messaging.chat_messages
WHERE sender_character_id = sqlc.arg(sender_character_id)
  AND client_msg_id = sqlc.arg(client_msg_id)
  AND channel_type = 'LOBBY' AND channel_id IS NULL
  AND body = sqlc.arg(body);

-- name: ListRecentLobbyMessages :many
SELECT m.id, m.body, m.created_at, c.id AS sender_id, c.name AS sender_name,
       c.job_class_id, c.level
FROM messaging.chat_messages AS m
JOIN identity.character_profiles_v AS c ON c.id = m.sender_character_id
WHERE m.channel_type = 'LOBBY' AND m.channel_id IS NULL
  AND m.created_at > sqlc.arg(cutoff)::timestamptz
ORDER BY m.created_at DESC, m.id DESC
LIMIT 100;

-- name: DeleteExpiredLobbyMessagesBatch :execrows
WITH expired AS (
    SELECT id
    FROM messaging.chat_messages
    WHERE channel_type = 'LOBBY'
      AND created_at <= sqlc.arg(cutoff)::timestamptz
    ORDER BY created_at, id
    LIMIT sqlc.arg(batch_limit)::integer
    FOR UPDATE SKIP LOCKED
)
DELETE FROM messaging.chat_messages AS m
USING expired
WHERE m.id = expired.id;
