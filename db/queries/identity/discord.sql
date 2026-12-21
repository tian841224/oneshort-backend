-- 用途：Discord OAuth 登入、綁定、解除綁定、訪客原地升級與會員帳號合併的 SQL 查詢與寫入。
-- 時間一律由程式以注入的 clock 傳入，資料表沒有預設值。

-- name: LockDiscordAssignment :exec
-- 取得帳號鎖前先與同一外部身分的封禁互斥。雜湊碰撞只會增加等候，歸屬仍以完整身分查詢。
SELECT pg_advisory_xact_lock_shared(1869835589, hashtext(sqlc.arg(subject)::text));

-- name: FindAuthIdentityByProviderSubject :one
-- 依外部登入提供者與外部識別查詢已綁定的帳號。
SELECT id, account_id, provider, subject, created_at
FROM identity.auth_identities
WHERE provider = sqlc.arg(provider)
  AND subject = sqlc.arg(subject);

-- name: FindAuthIdentityByAccountProvider :one
-- 查詢指定帳號在指定提供者的外部登入綁定。
SELECT id, account_id, provider, subject, created_at
FROM identity.auth_identities
WHERE account_id = sqlc.arg(account_id)
  AND provider = sqlc.arg(provider);

-- name: InsertAuthIdentity :exec
-- 新增外部登入方式綁定。
INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
VALUES (sqlc.arg(id), sqlc.arg(account_id), sqlc.arg(provider), sqlc.arg(subject), sqlc.arg(created_at));

-- name: DeleteAuthIdentityByAccountProvider :execrows
-- 解除指定帳號的外部登入方式綁定。
DELETE FROM identity.auth_identities
WHERE account_id = sqlc.arg(account_id)
  AND provider = sqlc.arg(provider);

-- name: HasActiveBanForIdentity :one
-- 檢查外部登入方式（未綁定帳號前）是否目前有有效封禁。
SELECT EXISTS (
    SELECT 1
    FROM identity.bans
    WHERE provider = sqlc.arg(provider)
      AND subject = sqlc.arg(subject)::text
      AND lifted_at IS NULL
      AND (banned_until IS NULL OR banned_until > sqlc.arg(now))
)::boolean;

-- name: UpgradeGuestAccountWithDiscord :execrows
-- 尚未過期的訪客帳號首次以未綁定 Discord 登入時，原地升級為正式會員。
UPDATE identity.accounts
SET kind = 'MEMBER',
    upgraded_at = sqlc.arg(upgraded_at)
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NULL;

-- name: ListLoginCharacters :many
-- 只鎖登入會員的角色，保留停用資訊以選出目前可用的角色。
SELECT id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url
FROM identity.characters
WHERE account_id = sqlc.arg(account_id)
ORDER BY id
FOR SHARE;

-- name: HasDiscordIdentity :one
SELECT EXISTS (
    SELECT 1 FROM identity.auth_identities
    WHERE account_id = sqlc.arg(account_id) AND provider = 'DISCORD'
);
