-- 用途：寫入問題回報並查詢公開回報，兩者都只回傳公開欄位。

-- name: InsertBugReport :one
INSERT INTO moderation.bug_reports (id, title, description, contact, reporter_account_id, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $6)
RETURNING id, title, description, status, developer_reply, created_at, updated_at;

-- name: ListPublicBugReports :many
-- 先限定全站可見的最新 50 筆，使用舊游標也不能翻到更早的回報。
WITH recent AS (
    SELECT id, title, description, status, developer_reply, created_at, updated_at
    FROM moderation.bug_reports
    WHERE visibility = 'PUBLIC'
    ORDER BY created_at DESC, id DESC
    LIMIT 50
)
SELECT id, title, description, status, developer_reply, created_at, updated_at
FROM recent
WHERE (created_at, id) < (COALESCE(sqlc.narg(before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);
