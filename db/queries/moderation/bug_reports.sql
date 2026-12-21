-- 用途：分開查詢公開回報與管理資料，管理員更新前先鎖住單筆回報。

-- name: InsertBugReport :one
INSERT INTO moderation.bug_reports (id, title, description, contact, reporter_account_id, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $6)
RETURNING *;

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

-- name: ListAdminBugReports :many
SELECT * FROM moderation.bug_reports
WHERE (created_at, id) < (COALESCE(sqlc.narg(before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);

-- name: ListAdminBugReportsByStatus :many
SELECT * FROM moderation.bug_reports
WHERE status = sqlc.arg(status)
  AND (created_at, id) < (COALESCE(sqlc.narg(before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);

-- name: GetAdminBugReport :one
SELECT * FROM moderation.bug_reports WHERE id = $1;

-- name: GetBugReportForUpdate :one
SELECT * FROM moderation.bug_reports WHERE id = $1 FOR UPDATE;

-- name: UpdateBugReport :one
UPDATE moderation.bug_reports
SET status = $2, developer_reply = $3, updated_at = GREATEST(updated_at, sqlc.arg(changed_at)::timestamptz),
    visibility = sqlc.arg(visibility), hidden_at = sqlc.narg(hidden_at),
    hidden_by = sqlc.narg(hidden_by), hidden_reason = sqlc.narg(hidden_reason)
WHERE id = $1
RETURNING *;

-- name: LogBugReportVisibility :exec
INSERT INTO moderation.bug_report_visibility_log (report_id, actor_id, visibility, reason, changed_at)
VALUES ($1, $2, $3, $4, $5);
