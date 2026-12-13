-- 用途：快速登入的查詢與寫入：代碼狀態查詢、會員註冊、訪客原地升級、登入與切換帳號、
-- 訪客帳號刪除、封禁檢查。

-- name: FindQuickLoginStatus :one
-- 依已正規化的角色代碼查詢帳號是否已設定 PIN；不過濾軟刪除角色，避免洩漏角色狀態。
SELECT (a.pin_hash IS NOT NULL)::boolean AS has_pin
FROM identity.characters AS c
JOIN identity.accounts AS a ON a.id = c.account_id
WHERE c.code = sqlc.arg(code);

-- name: FindQuickLoginTarget :one
-- 無鎖查詢角色代碼是否存在，以及目標帳號與 PIN 雜湊（於交易外驗證 PIN 與節流檢查使用）。
SELECT c.id AS character_id, a.id AS account_id, a.pin_hash
FROM identity.characters AS c
JOIN identity.accounts AS a ON a.id = c.account_id
WHERE c.code = sqlc.arg(code);

-- name: LockAccountsForUpdate :many
-- 依帳號 ID 升序一次鎖定多個帳號，避免多帳號操作死結。
SELECT id, kind, is_admin, pin_hash, guest_expired_at, merged_into
FROM identity.accounts
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: LockAccountsForLogin :many
-- 跨帳號登入可能等待隊伍異動，必須允許該交易檢查通知收件帳號的外鍵。
SELECT id, kind, is_admin, pin_hash, guest_expired_at, merged_into
FROM identity.accounts
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR NO KEY UPDATE;

-- name: FindActiveSessionByID :one
-- 在交易內重讀並確認呼叫者的 session 仍有效。
SELECT s.id, c.id AS current_character_id
FROM identity.sessions AS s
LEFT JOIN identity.characters AS c
    ON c.id = s.current_character_id AND c.account_id = s.account_id AND c.deleted_at IS NULL
WHERE s.id = sqlc.arg(id)
  AND s.account_id = sqlc.arg(account_id)
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(now);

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
