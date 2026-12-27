-- 用途：寫入聊天訊息、核對重送、查詢歷史與分批清理過期資料。

-- name: InsertChatMessage :one
INSERT INTO messaging.chat_messages
    (channel_type, channel_id, sender_character_id, client_msg_id, body, body_html, body_html_sha256,
     mention_character_id, created_at)
VALUES (sqlc.arg(channel_type), sqlc.narg(channel_id), sqlc.arg(sender_character_id), sqlc.arg(client_msg_id),
        sqlc.narg(body), sqlc.narg(body_html), sqlc.narg(body_html_sha256),
        sqlc.narg(mention_character_id), sqlc.arg(created_at))
ON CONFLICT ON CONSTRAINT chat_messages_client_msg_uq DO NOTHING
RETURNING id, created_at;

-- name: FindChatMention :one
-- 只有可見期間內在同一聊天室發過言的角色才能被 tag。
SELECT c.id, c.name, c.account_id, c.account_kind
FROM identity.character_profiles_v AS c
WHERE c.id = sqlc.arg(character_id)
  AND EXISTS (
      SELECT 1 FROM messaging.chat_messages AS m
      WHERE m.sender_character_id = c.id
        AND m.channel_type = sqlc.arg(channel_type) AND m.channel_id IS NOT DISTINCT FROM sqlc.narg(channel_id)::uuid
        AND m.created_at > sqlc.arg(cutoff)::timestamptz
  );

-- name: HasChatClientID :one
SELECT EXISTS (
    SELECT 1 FROM messaging.chat_messages WHERE client_msg_id = sqlc.arg(client_msg_id)
);

-- name: FindChatMessageByClientID :one
SELECT id, created_at
FROM messaging.chat_messages
WHERE sender_character_id = sqlc.arg(sender_character_id)
  AND client_msg_id = sqlc.arg(client_msg_id)
  AND channel_type = sqlc.arg(channel_type) AND channel_id IS NOT DISTINCT FROM sqlc.narg(channel_id)::uuid
  AND body IS NOT DISTINCT FROM sqlc.narg(body)::text
  AND body_html_sha256 IS NOT DISTINCT FROM sqlc.narg(body_html_sha256)::bytea;

-- name: ListRecentLobbyMessages :many
SELECT m.id, m.body, m.created_at, c.id AS sender_id, c.name AS sender_name, c.player_code,
       c.job_class_id, c.level, t.id AS mention_id, t.name AS mention_name
FROM messaging.chat_messages AS m
JOIN identity.character_profiles_v AS c ON c.id = m.sender_character_id
LEFT JOIN identity.character_profiles_v AS t ON t.id = m.mention_character_id
WHERE m.channel_type = 'LOBBY' AND m.channel_id IS NULL
  AND m.created_at > sqlc.arg(cutoff)::timestamptz
ORDER BY m.created_at DESC, m.id DESC
LIMIT 100;

-- name: ListRecentPartyMessages :many
SELECT m.id, m.body, m.created_at, c.id AS sender_id, c.name AS sender_name, c.player_code,
       c.job_class_id, c.level, t.id AS mention_id, t.name AS mention_name
FROM messaging.chat_messages AS m
JOIN identity.character_profiles_v AS c ON c.id = m.sender_character_id
LEFT JOIN identity.character_profiles_v AS t ON t.id = m.mention_character_id
WHERE m.channel_type = 'PARTY' AND m.channel_id = sqlc.arg(party_id)::uuid
  AND m.id > sqlc.arg(after_id)::bigint AND m.created_at > sqlc.arg(cutoff)::timestamptz
ORDER BY m.created_at DESC, m.id DESC
LIMIT 100;

-- 先限定整個公會可讀的最新一百則，再套用分頁游標。
-- name: ListRecentGuildMessages :many
SELECT m.id, m.body_html, (m.body_html_sha256 IS NULL)::boolean AS needs_sanitizing, m.created_at,
       c.id AS sender_id, c.name AS sender_name, c.player_code, c.job_class_id, c.level
FROM (
    SELECT id, body_html, body_html_sha256, created_at, sender_character_id
    FROM messaging.chat_messages
    WHERE channel_type = 'GUILD' AND channel_id = sqlc.arg(guild_id)::uuid
      AND created_at > sqlc.arg(cutoff)::timestamptz
    ORDER BY created_at DESC, id DESC
    LIMIT 100
) AS m
JOIN identity.character_profiles_v AS c ON c.id = m.sender_character_id
WHERE sqlc.narg(cursor_created_at)::timestamptz IS NULL
   OR (m.created_at, m.id) < (sqlc.narg(cursor_created_at)::timestamptz, sqlc.arg(cursor_id)::bigint)
ORDER BY m.created_at DESC, m.id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: DeleteExpiredChatMessagesBatch :execrows
WITH expired AS (
    SELECT old.id
    FROM messaging.chat_messages AS old
    WHERE old.channel_type = sqlc.arg(channel_type)
      AND old.created_at <= sqlc.arg(cutoff)::timestamptz
    ORDER BY old.created_at, old.id
    LIMIT sqlc.arg(batch_limit)::integer
    FOR UPDATE SKIP LOCKED
)
DELETE FROM messaging.chat_messages AS m
USING expired
WHERE m.id = expired.id;

-- name: DeletePartiesChat :exec
DELETE FROM messaging.chat_messages
WHERE channel_type = 'PARTY' AND channel_id = ANY(sqlc.arg(party_ids)::uuid[]);
