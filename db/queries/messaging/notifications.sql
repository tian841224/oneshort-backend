-- 用途：messaging 模組通知與通知偏好的 SQL 查詢，涵蓋 keyset 分頁列表、未讀計數、已讀更新、刪除、
-- 跨模組批次寫入、偏好讀寫與 7 天到期分批清除。觸發者角色資料透過 identity.character_profiles_v 讀取。

-- name: ListNotificationsFirstPage :many
-- 依建立時間與主鍵降序讀取使用者第一頁通知，並 JOIN 角色顯示資料。
SELECT
    n.id,
    n.type,
    n.data,
    n.actor_character_id,
    n.read_at,
    n.created_at,
    c.code AS actor_code,
    c.name AS actor_name,
    c.job_class_id AS actor_job_class_id,
    c.level AS actor_level
FROM messaging.notifications AS n
LEFT JOIN identity.character_profiles_v AS c
    ON c.id = n.actor_character_id
WHERE n.account_id = sqlc.arg(account_id)
ORDER BY n.created_at DESC, n.id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: ListNotificationsAfterCursor :many
-- 依 keyset 游標（created_at, id）降序讀取下一頁通知，並 JOIN 角色顯示資料。
SELECT
    n.id,
    n.type,
    n.data,
    n.actor_character_id,
    n.read_at,
    n.created_at,
    c.code AS actor_code,
    c.name AS actor_name,
    c.job_class_id AS actor_job_class_id,
    c.level AS actor_level
FROM messaging.notifications AS n
LEFT JOIN identity.character_profiles_v AS c
    ON c.id = n.actor_character_id
WHERE n.account_id = sqlc.arg(account_id)
  AND (n.created_at, n.id) < (sqlc.arg(cursor_created_at)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER BY n.created_at DESC, n.id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: FindActorProfilesByIDs :many
-- 依角色 ID 陣列批次查詢目前顯示資料，供寫入通知後組裝即時事件 payload。
SELECT
    id,
    code,
    name,
    job_class_id,
    level
FROM identity.character_profiles_v
WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: CountUnreadNotifications :one
-- 計算指定帳號的未讀通知數量（命中部分索引 notifications_account_unread_idx）。
SELECT COUNT(*)
FROM messaging.notifications
WHERE account_id = sqlc.arg(account_id)
  AND read_at IS NULL;

-- name: MarkNotificationRead :execrows
-- 將屬於指定帳號的單筆通知標記為已讀；若原本已讀則保留原 read_at。
UPDATE messaging.notifications
SET read_at = COALESCE(read_at, sqlc.arg(read_at))
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id);

-- name: FindNotificationByID :one
-- 讀取屬於指定帳號的單筆通知（含最新角色資料）。
SELECT
    n.id,
    n.type,
    n.data,
    n.actor_character_id,
    n.read_at,
    n.created_at,
    c.code AS actor_code,
    c.name AS actor_name,
    c.job_class_id AS actor_job_class_id,
    c.level AS actor_level
FROM messaging.notifications AS n
LEFT JOIN identity.character_profiles_v AS c
    ON c.id = n.actor_character_id
WHERE n.id = sqlc.arg(id)
  AND n.account_id = sqlc.arg(account_id);

-- name: MarkAllNotificationsRead :execrows
-- 將指定帳號目前所有未讀通知標記為已讀，回傳實際更新筆數。
UPDATE messaging.notifications
SET read_at = sqlc.arg(read_at)
WHERE account_id = sqlc.arg(account_id)
  AND read_at IS NULL;

-- name: DeleteNotification :execrows
-- 刪除屬於指定帳號的單筆通知，回傳實際刪除筆數。
DELETE FROM messaging.notifications
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id);

-- name: DeleteReadNotifications :execrows
-- 刪除指定帳號所有已讀通知，未讀通知不受影響。
DELETE FROM messaging.notifications
WHERE account_id = sqlc.arg(account_id)
  AND read_at IS NOT NULL;

-- name: InsertNotifications :exec
-- 批次寫入多筆個人通知；actor_character_ids 傳入零值 UUID 時轉存為 NULL。
INSERT INTO messaging.notifications (
    id,
    account_id,
    type,
    data,
    actor_character_id,
    created_at
)
SELECT
    unnest(sqlc.arg(ids)::uuid[]),
    unnest(sqlc.arg(account_ids)::uuid[]),
    unnest(sqlc.arg(types)::text[]),
    unnest(sqlc.arg(datas)::jsonb[]),
    NULLIF(unnest(sqlc.arg(actor_character_ids)::uuid[]), '00000000-0000-0000-0000-000000000000'::uuid),
    unnest(sqlc.arg(created_ats)::timestamptz[]);

-- name: MoveNotificationsToAccount :exec
UPDATE messaging.notifications
SET account_id = sqlc.arg(target_account_id)
WHERE account_id = sqlc.arg(source_account_id);

-- name: FindNotificationPreferencesByAccounts :many
-- 批次讀取多個帳號的通知偏好設定，供 Notify 過濾待寫入通知。
SELECT
    account_id,
    party_invites,
    application_status,
    discord_dm,
    marketing,
    updated_at
FROM messaging.notification_preferences
WHERE account_id = ANY(sqlc.arg(account_ids)::uuid[]);

-- name: FindNotificationPreferences :one
-- 讀取單一帳號的通知偏好設定。
SELECT
    account_id,
    party_invites,
    application_status,
    discord_dm,
    marketing,
    updated_at
FROM messaging.notification_preferences
WHERE account_id = sqlc.arg(account_id);

-- name: UpsertNotificationPreferences :one
-- 新增或覆寫指定帳號的通知偏好設定。
INSERT INTO messaging.notification_preferences (
    account_id,
    party_invites,
    application_status,
    discord_dm,
    marketing,
    updated_at
) VALUES (
    sqlc.arg(account_id),
    sqlc.arg(party_invites),
    sqlc.arg(application_status),
    sqlc.arg(discord_dm),
    sqlc.arg(marketing),
    sqlc.arg(updated_at)
)
ON CONFLICT ON CONSTRAINT notification_preferences_pk DO UPDATE SET
    party_invites = EXCLUDED.party_invites,
    application_status = EXCLUDED.application_status,
    discord_dm = EXCLUDED.discord_dm,
    marketing = EXCLUDED.marketing,
    updated_at = EXCLUDED.updated_at
RETURNING
    account_id,
    party_invites,
    application_status,
    discord_dm,
    marketing,
    updated_at;

-- name: DeleteExpiredNotificationsBatch :execrows
-- 以 FOR UPDATE SKIP LOCKED 分批刪除建立超過保留期限的通知（不論已讀或未讀）。
WITH target AS (
    SELECT t.id
    FROM messaging.notifications AS t
    WHERE t.created_at <= sqlc.arg(cutoff)
    ORDER BY t.created_at ASC
    LIMIT sqlc.arg(batch_limit)::integer
    FOR UPDATE OF t SKIP LOCKED
)
DELETE FROM messaging.notifications AS n
USING target
WHERE n.id = target.id;
