-- 用途：管理平台帳號或 Discord 身分的封禁，逐輪保留封禁及解除紀錄。

-- name: LockDiscordBan :exec
-- 先與同身分的封禁、登入及綁定互斥，尚未綁定的身分也適用。
SELECT pg_advisory_xact_lock(1869835589, hashtext(sqlc.arg(subject)::text));

-- name: FindDiscordBanTarget :one
SELECT i.account_id, a.is_admin
FROM identity.auth_identities i
JOIN identity.accounts a ON a.id = i.account_id
WHERE i.provider = 'DISCORD' AND i.subject = sqlc.arg(subject);

-- name: HasActivePlatformBan :one
-- 只檢查直接指定帳號的封禁，同時綁定的 Discord 身分可另行封禁。
SELECT EXISTS (
    SELECT 1 FROM identity.bans
    WHERE account_id = sqlc.arg(account_id)::uuid
      AND lifted_at IS NULL
      AND (banned_until IS NULL OR banned_until > sqlc.arg(now)::timestamptz)
)::boolean;

-- name: InsertBan :one
INSERT INTO identity.bans (id, provider, subject, account_id, reason, banned_by, banned_until, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, subject, account_id, reason, banned_by, banned_until, created_at, lifted_at, lifted_by, 'ACTIVE'::text AS status;

-- name: LockBan :one
SELECT id FROM identity.bans WHERE id = $1 FOR UPDATE;

-- name: LiftBan :exec
-- 只解除指定的有效封禁，已解除、已到期的紀錄及其他輪次都不變。
UPDATE identity.bans
SET lifted_at = GREATEST(created_at, sqlc.arg(now)::timestamptz), lifted_by = sqlc.arg(lifted_by)
WHERE id = sqlc.arg(id) AND lifted_at IS NULL
  AND (banned_until IS NULL OR banned_until > sqlc.arg(now)::timestamptz);

-- name: ListBans :many
-- 查詢和回應共用同一時間點的狀態，已解除的紀錄就算超過原期限也仍是已解除。
WITH history AS (
    SELECT id, subject, account_id, reason, banned_by, banned_until, created_at, lifted_at, lifted_by,
           CASE WHEN lifted_at IS NOT NULL THEN 'LIFTED'
                WHEN banned_until <= sqlc.arg(now)::timestamptz THEN 'EXPIRED'
                ELSE 'ACTIVE' END::text AS status
    FROM identity.bans
    WHERE (sqlc.narg(subject)::text IS NULL OR (provider = 'DISCORD' AND subject = sqlc.narg(subject)::text))
      AND (sqlc.narg(account_id)::uuid IS NULL OR account_id = sqlc.narg(account_id)::uuid)
      -- 永久封禁沒有結束時間；仍有效者的結束時間晚於 cutoff，兩者都會列出。
      AND (COALESCE(lifted_at, banned_until) IS NULL OR COALESCE(lifted_at, banned_until) > sqlc.arg(retention_cutoff)::timestamptz)
      AND (created_at, id) < (COALESCE(sqlc.narg(before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
)
SELECT * FROM history
WHERE sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);
