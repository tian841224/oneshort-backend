-- 用途：角色管理、切換目前角色與更新 PIN 的 SQL 查詢與寫入。
-- 時間一律由程式以注入的 clock 傳入，資料表沒有預設值。

-- name: ListCharactersByAccount :many
-- 依建立時間升序回傳帳號的全部角色（包含已停用角色）。
SELECT id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url
FROM identity.characters
WHERE account_id = sqlc.arg(account_id)
ORDER BY created_at ASC, id ASC;

-- name: ListCharactersByAccountForUpdate :many
-- 依主鍵升序鎖定帳號的全部角色，於檢查主要角色保護或切換主角色前呼叫。
SELECT id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url
FROM identity.characters
WHERE account_id = sqlc.arg(account_id)
ORDER BY id ASC
FOR UPDATE;

-- name: CreateCharacter :exec
-- 新增會員角色；帳號沒有啟用角色時由呼叫端指定為主要角色。
INSERT INTO identity.characters (
    id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, avatar_url
)
VALUES (
    sqlc.arg(id), sqlc.arg(account_id), sqlc.arg(code), sqlc.arg(name),
    sqlc.arg(job_class_id), sqlc.arg(level), sqlc.arg(is_primary), sqlc.arg(created_at), sqlc.arg(created_at),
    sqlc.narg(avatar_url)
);

-- name: UpdateCharacter :one
-- 更新指定帳號的角色資料、頭像與停用狀態。
UPDATE identity.characters
SET code = sqlc.narg(code),
    name = sqlc.arg(name),
    job_class_id = sqlc.arg(job_class_id),
    level = sqlc.arg(level),
    is_primary = sqlc.arg(is_primary),
    updated_at = sqlc.arg(updated_at),
    deleted_at = sqlc.narg(deleted_at),
    avatar_url = sqlc.narg(avatar_url)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
RETURNING id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url;

-- name: SoftDeleteCharacter :execrows
-- 軟刪除尚未停用的角色，同時解除主要角色標記。
UPDATE identity.characters
SET deleted_at = sqlc.arg(deleted_at),
    is_primary = false,
    updated_at = sqlc.arg(deleted_at)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND deleted_at IS NULL;

-- name: ClearPrimaryCharacter :exec
-- 清除帳號目前的主要角色標記，必須在設定新的主要角色之前呼叫。
UPDATE identity.characters
SET is_primary = false,
    updated_at = sqlc.arg(updated_at)
WHERE account_id = sqlc.arg(account_id)
  AND is_primary = true;

-- name: SetPrimaryCharacter :one
-- 將指定的未停用角色設為帳號的主要角色。
UPDATE identity.characters
SET is_primary = true,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND deleted_at IS NULL
RETURNING id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url;

-- name: UpdateSessionCurrentCharacter :execrows
-- 切換有效 session 的目前使用角色。
UPDATE identity.sessions
SET current_character_id = sqlc.arg(character_id)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND revoked_at IS NULL
  AND expires_at > sqlc.arg(now);

-- name: ClearSessionsCurrentCharacter :execrows
-- 停用角色時清空該帳號未撤銷 session 對該角色的指向。
UPDATE identity.sessions
SET current_character_id = NULL
WHERE account_id = sqlc.arg(account_id)
  AND current_character_id = sqlc.arg(character_id)
  AND revoked_at IS NULL;

-- name: FindPINUpdateTarget :one
-- 無鎖讀取有效 session 所屬帳號的 PIN 雜湊，於交易外決定是否要驗證舊 PIN；session 失效時查不到列。
SELECT a.pin_hash
FROM identity.sessions AS s
JOIN identity.accounts AS a ON a.id = s.account_id
WHERE s.id = sqlc.arg(session_id)
  AND s.account_id = sqlc.arg(account_id)
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(now)
  AND a.guest_expired_at IS NULL
  AND a.merged_into IS NULL;

-- name: UpdateAccountPIN :execrows
-- 設定或覆蓋會員帳號的 PIN 雜湊。
UPDATE identity.accounts
SET pin_hash = sqlc.arg(pin_hash)
WHERE id = sqlc.arg(id)
  AND kind = 'MEMBER';

-- name: GetOwnedCharacterForUpdate :one
-- 鎖定指定帳號名下的一個角色（含已停用）；別人的角色或不存在的 ID 查不到列。
SELECT id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url
FROM identity.characters
WHERE id = sqlc.arg(id) AND account_id = sqlc.arg(account_id)
FOR UPDATE;

-- name: GetCharacterForShare :one
-- 以共享鎖鎖定任一帳號底下的角色（含已停用），讓別人無法同時修改或刪除它；不存在時查不到列。
SELECT id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url
FROM identity.characters
WHERE id = sqlc.arg(id)
FOR SHARE;

-- name: GetActiveCharacterAvatarURL :one
-- 取得未停用角色已儲存的頭像連結；角色不存在、已停用或沒有設定頭像時查不到列。
SELECT avatar_url
FROM identity.characters
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
  AND avatar_url IS NOT NULL;
