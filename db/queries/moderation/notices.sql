-- 用途：序列化跑馬燈的替換和清除，查詢目前唯一啟用的內容。

-- name: LockNotices :exec
-- 首次設定時還沒有可以鎖定的跑馬燈。
SELECT pg_advisory_xact_lock(1869835588, 2);

-- name: GetActiveNotice :one
SELECT * FROM moderation.notices WHERE active;

-- name: DeactivateNotice :execrows
UPDATE moderation.notices SET active = false WHERE active;

-- name: InsertNotice :one
INSERT INTO moderation.notices (id, content, created_by, created_at)
VALUES ($1, $2, $3, $4)
RETURNING *;
