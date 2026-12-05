-- 用途：快速登入的查詢與寫入：代碼狀態查詢、會員註冊、訪客原地升級、登入與切換帳號、
-- 訪客帳號刪除、封禁檢查，以及 PostgreSQL 三層 PIN 錯誤節流。

-- name: FindQuickLoginStatus :one
-- 依已正規化的角色代碼查詢帳號是否已設定 PIN；不過濾軟刪除角色，避免洩漏角色狀態。
SELECT (a.pin_hash IS NOT NULL)::boolean AS has_pin
FROM identity.characters AS c
JOIN identity.accounts AS a ON a.id = c.account_id
WHERE c.code = sqlc.arg(code);

-- name: FindCharacterByCode :one
-- 無鎖查詢角色代碼是否存在，找出要鎖定的帳號鍵。
SELECT id, account_id
FROM identity.characters
WHERE code = sqlc.arg(code);

-- name: LockAccountsForUpdate :many
-- 依帳號 ID 升序一次鎖定多個帳號，避免多帳號操作死結。
SELECT id, kind, is_admin, pin_hash, guest_expired_at
FROM identity.accounts
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: FindActiveSessionByID :one
-- 在交易內重讀並確認呼叫者的 session 仍有效。
SELECT id
FROM identity.sessions
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND revoked_at IS NULL
  AND expires_at > sqlc.arg(now);

-- name: GetCharacterByCodeForUpdate :one
-- 上鎖並重讀指定角色代碼的完整資料。
SELECT id, account_id, code, name, job_class_id, level, is_primary, deleted_at
FROM identity.characters
WHERE code = sqlc.arg(code)
FOR UPDATE;

-- name: GetPrimaryCharacterForUpdate :one
-- 上鎖並讀取帳號目前未刪除的主角色（用於訪客原地升級）。
SELECT id, account_id, code, name, job_class_id, level
FROM identity.characters
WHERE account_id = sqlc.arg(account_id)
  AND is_primary = true
  AND deleted_at IS NULL
FOR UPDATE;

-- name: CreateMemberAccount :exec
INSERT INTO identity.accounts (id, kind, pin_hash, created_at)
VALUES (sqlc.arg(id), 'MEMBER', sqlc.arg(pin_hash), sqlc.arg(created_at));

-- name: CreateMemberPrimaryCharacter :exec
INSERT INTO identity.characters (
    id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at
)
VALUES (
    sqlc.arg(id), sqlc.arg(account_id), sqlc.arg(code), sqlc.arg(name),
    sqlc.arg(job_class_id), sqlc.arg(level), true, sqlc.arg(created_at), sqlc.arg(created_at)
);

-- name: UpgradeGuestAccount :execrows
-- 將尚未過期的訪客帳號原地升級為會員並寫入 PIN 雜湊。
UPDATE identity.accounts
SET kind = 'MEMBER',
    pin_hash = sqlc.arg(pin_hash),
    upgraded_at = sqlc.arg(upgraded_at)
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NULL;

-- name: UpgradeGuestCharacter :execrows
-- 訪客原地升級時覆蓋角色資料並補上角色代碼。
UPDATE identity.characters
SET code = sqlc.arg(code),
    name = sqlc.arg(name),
    job_class_id = sqlc.arg(job_class_id),
    level = sqlc.arg(level),
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND deleted_at IS NULL;

-- name: CreateMemberSession :exec
INSERT INTO identity.sessions (
    id, token_hash, account_id, current_character_id, created_at, last_seen_at,
    expires_at, absolute_expires_at, user_agent, ip
)
VALUES (
    sqlc.arg(id), sqlc.arg(token_hash), sqlc.arg(account_id), sqlc.arg(current_character_id),
    sqlc.arg(created_at), sqlc.arg(created_at), sqlc.arg(expires_at),
    sqlc.arg(absolute_expires_at), sqlc.narg(user_agent), sqlc.narg(ip)
);

-- name: ListActiveSessionIDsByAccount :many
-- 合併刪除訪客帳號前先收集有效 session，以便 commit 後廣播撤銷。
SELECT id
FROM identity.sessions
WHERE account_id = sqlc.arg(account_id)
  AND revoked_at IS NULL
  AND expires_at > sqlc.arg(now);

-- name: DeleteGuestAccount :execrows
-- 合併完成後刪除訪客帳號，角色與 session 會隨外鍵連帶清除。
DELETE FROM identity.accounts
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST';

-- name: HasActiveBanForAccount :one
-- 檢查帳號綁定的外部登入方式目前是否有效封禁（未解除且未過期）。
SELECT EXISTS (
    SELECT 1
    FROM identity.auth_identities AS i
    JOIN identity.bans AS b ON b.provider = i.provider AND b.subject = i.subject
    WHERE i.account_id = sqlc.arg(account_id)
      AND b.lifted_at IS NULL
      AND (b.banned_until IS NULL OR b.banned_until > sqlc.arg(now))
)::boolean;

-- name: RevokeAllAccountSessions :many
-- 命中封禁時撤銷帳號的全部未撤銷 session 並回傳其 ID 以廣播失效。
UPDATE identity.sessions
SET revoked_at = sqlc.arg(revoked_at)
WHERE account_id = sqlc.arg(account_id)
  AND revoked_at IS NULL
RETURNING id;

-- name: LockAuthThrottles :many
-- 依鍵升序上鎖（來源 IP 與來源×帳號兩層）以檢查目前是否處於鎖定狀態。
SELECT key, failures, window_started_at, locked_until
FROM identity.auth_throttles
WHERE key = ANY(sqlc.arg(keys)::text[])
ORDER BY key
FOR UPDATE;

-- name: FindAuthThrottle :one
-- 無鎖讀取節流列（用於判斷全站警戒狀態）。
SELECT key, failures, window_started_at, locked_until
FROM identity.auth_throttles
WHERE key = sqlc.arg(key);

-- name: EnsureAuthThrottle :exec
-- 確保節流列存在，不存在時以 0 次失敗初始化。
INSERT INTO identity.auth_throttles (key, failures, window_started_at)
VALUES (sqlc.arg(key), 0, sqlc.arg(now))
ON CONFLICT ON CONSTRAINT auth_throttles_pk DO NOTHING;

-- name: GetAuthThrottleForUpdate :one
SELECT key, failures, window_started_at, locked_until
FROM identity.auth_throttles
WHERE key = sqlc.arg(key)
FOR UPDATE;

-- name: UpdateAuthThrottle :exec
UPDATE identity.auth_throttles
SET failures = sqlc.arg(failures),
    window_started_at = sqlc.arg(window_started_at),
    locked_until = sqlc.narg(locked_until)
WHERE key = sqlc.arg(key);

-- name: DeleteAuthThrottle :exec
-- 登入成功時清除來源×帳號層的錯誤計數。
DELETE FROM identity.auth_throttles
WHERE key = sqlc.arg(key);
