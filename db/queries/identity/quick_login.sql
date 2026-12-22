-- 用途：快速登入的查詢與寫入：註冊帳號查詢、會員註冊、訪客原地升級、登入與切換帳號、
-- 舊身分失效與封禁檢查。

-- name: FindQuickLoginTarget :one
-- 無鎖查詢註冊帳號對應的會員與 PIN 雜湊（於交易外驗證 PIN 與節流檢查使用）。
-- accounts_pin_account_name_ck 保證有註冊帳號就有 PIN。
SELECT id AS account_id, pin_hash::text AS pin_hash
FROM identity.accounts
WHERE account_name = sqlc.arg(account_name)::text;

-- name: LockAccountName :exec
-- 以交易鎖保護尚未被占用的註冊帳號。雜湊碰撞只會增加等待。
SELECT pg_advisory_xact_lock(1869835591, hashtext(sqlc.arg(account_name)::text));

-- name: IsAccountNameTaken :one
-- 取得交易鎖後再以獨立敘述重查。
SELECT EXISTS (
    SELECT 1 FROM identity.accounts WHERE account_name = sqlc.arg(account_name)::text
)::boolean;

-- name: LockAccountsForUpdate :many
-- 依帳號 ID 升序一次鎖定多個帳號，避免多帳號操作死結。
SELECT id, kind, is_admin, pin_hash, guest_expired_at, merged_into
FROM identity.accounts
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: LockAccountsNoKeyUpdate :many
-- 等待隊伍鎖的交易仍須允許檢查通知收件帳號的外鍵。
SELECT id, kind, is_admin, pin_hash, guest_expired_at, merged_into
FROM identity.accounts
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR NO KEY UPDATE;

-- name: FindActiveSessionByID :one
-- 在交易內重讀並確認呼叫者的 session 仍有效，帳號已結束訪客身分或已被合併時查不到。
SELECT s.id, c.id AS current_character_id
FROM identity.sessions AS s
JOIN identity.accounts AS a ON a.id = s.account_id
LEFT JOIN identity.characters AS c
    ON c.id = s.current_character_id AND c.account_id = s.account_id AND c.deleted_at IS NULL
WHERE s.id = sqlc.arg(id)
  AND s.account_id = sqlc.arg(account_id)
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(now)
  AND a.guest_expired_at IS NULL
  AND a.merged_into IS NULL;

-- name: GetPrimaryCharacterForUpdate :one
-- 鎖定訪客原地升級使用的主角色，同時允許隊伍通知檢查角色外鍵。
SELECT id, account_id, name, job_class_id, level
FROM identity.characters
WHERE account_id = sqlc.arg(account_id)
  AND is_primary = true
  AND deleted_at IS NULL
FOR NO KEY UPDATE;

-- name: CreateMemberAccount :exec
-- Discord 註冊沒有註冊帳號與 PIN。
INSERT INTO identity.accounts (id, kind, account_name, pin_hash, created_at)
VALUES (sqlc.arg(id), 'MEMBER', sqlc.narg(account_name), sqlc.narg(pin_hash), sqlc.arg(created_at));

-- name: UpgradeGuestAccount :execrows
-- 將尚未過期的訪客帳號原地升級為會員，並寫入註冊帳號與 PIN 雜湊。
UPDATE identity.accounts
SET kind = 'MEMBER',
    account_name = sqlc.arg(account_name),
    pin_hash = sqlc.arg(pin_hash),
    upgraded_at = sqlc.arg(upgraded_at)
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NULL;

-- name: UpgradeGuestCharacter :execrows
-- 訪客原地升級時寫入確認後的資料與玩家代碼。
UPDATE identity.characters
SET player_code = sqlc.arg(player_code),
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

-- name: HasActiveBanForAccount :one
-- 平台帳號或目前綁定的 Discord 任一仍有效封禁，就不能登入。
SELECT EXISTS (
    SELECT 1 FROM identity.unlifted_account_bans_v AS b
    WHERE b.account_id = sqlc.arg(account_id)::uuid
      AND (b.banned_until IS NULL OR b.banned_until > sqlc.arg(now))
)::boolean;

-- name: RevokeAllAccountSessions :many
-- 訪客身分結束或命中封禁時撤銷帳號的全部未撤銷 session 並回傳其 ID 以廣播失效。
UPDATE identity.sessions
SET revoked_at = sqlc.arg(revoked_at)
WHERE account_id = sqlc.arg(account_id)
  AND revoked_at IS NULL
RETURNING id;
