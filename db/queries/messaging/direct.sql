-- 用途：私訊固定雙方開聊角色，清單、已讀與離開均依帳號判斷。
-- name: InsertDirectRoom :execrows
INSERT INTO messaging.direct_rooms
    (id, low_account_id, high_account_id, low_character_id, high_character_id, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(low_account)::uuid, sqlc.arg(high_account)::uuid,
        sqlc.arg(low_character)::uuid, sqlc.arg(high_character)::uuid, sqlc.arg(updated_at))
ON CONFLICT ON CONSTRAINT direct_rooms_pair_uq DO NOTHING;

-- name: InheritDirectBans :exec
-- 已有的房間另由離開操作處理。新配對只保留禁止關係，不帶來源角色或歷史。
WITH pairs AS (
    SELECT unnest(sqlc.arg(room_ids)::uuid[]) AS room_id, unnest(sqlc.arg(peers)::uuid[]) AS peer_id
)
INSERT INTO messaging.direct_rooms (id, low_account_id, high_account_id, low_left, high_left, updated_at)
SELECT pairs.room_id, least(a.id, sqlc.arg(target)::uuid), greatest(a.id, sqlc.arg(target)::uuid),
       true, true, sqlc.arg(updated_at)::timestamptz
FROM pairs JOIN identity.direct_peers_v AS a ON a.id = pairs.peer_id
ORDER BY a.id
ON CONFLICT ON CONSTRAINT direct_rooms_pair_uq DO NOTHING;

-- name: LockDirectPair :one
SELECT * FROM messaging.direct_rooms
WHERE low_account_id = sqlc.arg(low_account)::uuid AND high_account_id = sqlc.arg(high_account)::uuid
FOR UPDATE;

-- name: HasOpenDirectPair :one
SELECT EXISTS(
    SELECT 1 FROM messaging.direct_rooms
    WHERE low_account_id = least(sqlc.arg(caller)::uuid, sqlc.arg(peer)::uuid)
      AND high_account_id = greatest(sqlc.arg(caller)::uuid, sqlc.arg(peer)::uuid)
      AND NOT low_left AND NOT high_left
)::boolean;

-- name: FindDirectRoom :one
SELECT * FROM messaging.direct_rooms
WHERE id = sqlc.arg(id) AND sqlc.arg(account_id)::uuid IN (low_account_id, high_account_id);

-- name: LockDirectRoom :one
SELECT * FROM messaging.direct_rooms
WHERE id = sqlc.arg(id) AND sqlc.arg(account_id)::uuid IN (low_account_id, high_account_id)
FOR UPDATE;

-- name: LockAccountDirectRooms :many
SELECT * FROM messaging.direct_rooms
WHERE low_account_id = ANY(sqlc.arg(accounts)::uuid[]) OR high_account_id = ANY(sqlc.arg(accounts)::uuid[])
ORDER BY id FOR UPDATE;

-- name: LeaveDirectRooms :execrows
UPDATE messaging.direct_rooms
SET low_left = low_left OR low_account_id IS NOT DISTINCT FROM sqlc.arg(account_id)::uuid,
    high_left = high_left OR high_account_id IS NOT DISTINCT FROM sqlc.arg(account_id)::uuid
WHERE id = ANY(sqlc.arg(room_ids)::uuid[]) AND sqlc.arg(account_id)::uuid IN (low_account_id, high_account_id);

-- name: TouchDirectRoom :exec
UPDATE messaging.direct_rooms SET updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND NOT low_left AND NOT high_left;

-- name: MarkDirectRead :execrows
UPDATE messaging.direct_rooms AS r
SET low_read = CASE WHEN r.low_account_id = sqlc.arg(account_id)::uuid THEN greatest(r.low_read, sqlc.arg(message_id)::bigint) ELSE r.low_read END,
    high_read = CASE WHEN r.high_account_id = sqlc.arg(account_id)::uuid THEN greatest(r.high_read, sqlc.arg(message_id)::bigint) ELSE r.high_read END
WHERE r.id = sqlc.arg(room_id)::uuid AND sqlc.arg(account_id)::uuid IN (r.low_account_id, r.high_account_id)
  AND EXISTS (SELECT 1 FROM messaging.chat_messages AS m
              WHERE m.channel_type = 'DIRECT' AND m.channel_id = r.id AND m.id = sqlc.arg(message_id)
                AND m.created_at > sqlc.arg(cutoff)::timestamptz);

-- name: ListDirectRooms :many
WITH rooms AS (
    SELECT id, updated_at, high_character_id AS peer_id, high_left AS peer_left, low_read AS read_id
    FROM messaging.direct_rooms
    WHERE low_account_id = sqlc.arg(account_id)::uuid AND NOT low_left
    UNION ALL
    SELECT id, updated_at, low_character_id, low_left, high_read
    FROM messaging.direct_rooms
    WHERE high_account_id = sqlc.arg(account_id)::uuid AND NOT high_left
), cards AS (
    SELECT * FROM rooms
    WHERE (sqlc.narg(room_id)::uuid IS NULL OR id = sqlc.narg(room_id))
      AND (sqlc.narg(before_time)::timestamptz IS NULL OR (updated_at, id) < (sqlc.narg(before_time), sqlc.arg(before_id)::uuid))
    ORDER BY updated_at DESC, id DESC
    LIMIT sqlc.arg(page_limit)::integer
)
SELECT r.id, r.updated_at, r.peer_left, c.id AS peer_id, c.name, c.job_class_id, c.level,
       (SELECT count(*) FROM messaging.chat_messages AS m
        WHERE m.channel_type = 'DIRECT' AND m.channel_id = r.id AND m.id > r.read_id
          AND m.sender_character_id = r.peer_id AND m.created_at > sqlc.arg(cutoff)::timestamptz)::bigint AS unread_count
FROM cards AS r
LEFT JOIN identity.character_profiles_v AS c ON c.id = r.peer_id
ORDER BY r.updated_at DESC, r.id DESC;

-- name: ListDirectMessages :many
SELECT m.id, m.body, m.created_at, c.id AS sender_id, c.name AS sender_name, c.job_class_id, c.level
FROM messaging.chat_messages AS m
JOIN identity.character_profiles_v AS c ON c.id = m.sender_character_id
WHERE m.channel_type = 'DIRECT' AND m.channel_id = sqlc.arg(room_id)::uuid
  AND m.created_at > sqlc.arg(cutoff)::timestamptz
  AND (sqlc.arg(before_id)::bigint = 0 OR m.id < sqlc.arg(before_id))
ORDER BY m.id DESC LIMIT sqlc.arg(page_limit)::integer;

-- name: HasRecentDirectMessages :one
SELECT EXISTS (
    SELECT 1 FROM messaging.direct_rooms AS r
    JOIN messaging.chat_messages AS m ON m.channel_type = 'DIRECT' AND m.channel_id = r.id
    WHERE sqlc.arg(account_id)::uuid IN (r.low_account_id,r.high_account_id)
      AND m.created_at > sqlc.arg(cutoff)::timestamptz
)::boolean;
