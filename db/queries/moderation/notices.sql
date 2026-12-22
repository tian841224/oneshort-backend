-- 用途：查詢目前唯一啟用的跑馬燈。

-- name: GetActiveNotice :one
SELECT id, content, created_at FROM moderation.notices WHERE active;
