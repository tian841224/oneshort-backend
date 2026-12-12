-- 用途：Discord OAuth 登入、綁定、解除綁定、訪客收養與會員帳號合併的 SQL 查詢與寫入。
-- 時間一律由程式以注入的 clock 傳入，資料表沒有預設值。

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

-- name: MoveAuthIdentitiesToAccount :execrows
-- 帳號合併時將來源帳號的外部登入綁定搬移到目標帳號。
UPDATE identity.auth_identities
SET account_id = sqlc.arg(target_account_id)
WHERE account_id = sqlc.arg(source_account_id);

-- name: HasActiveBanForIdentity :one
-- 檢查外部登入方式（未綁定帳號前）是否目前有有效封禁。
SELECT EXISTS (
    SELECT 1
    FROM identity.bans
    WHERE provider = sqlc.arg(provider)
      AND subject = sqlc.arg(subject)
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

-- name: AdoptGuestCharacter :execrows
-- 訪客登入既有會員帳號時，若目標帳號沒有任何未刪除角色，將訪客角色收養為目標帳號的主角色。
UPDATE identity.characters
SET account_id = sqlc.arg(target_account_id),
    is_primary = true,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(character_id)
  AND account_id = sqlc.arg(guest_account_id)
  AND deleted_at IS NULL;

-- name: ListCharactersByAccountsForUpdate :many
-- 依主鍵升序一次鎖定多個帳號的全部角色，避免多帳號操作死結。
SELECT id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at
FROM identity.characters
WHERE account_id = ANY(sqlc.arg(account_ids)::uuid[])
ORDER BY id ASC
FOR UPDATE;

-- name: MoveCharactersToAccount :execrows
-- 帳號合併時將來源帳號的全部角色搬移到目標帳號，且一律不設為主要角色。
UPDATE identity.characters
SET account_id = sqlc.arg(target_account_id),
    is_primary = false,
    updated_at = sqlc.arg(updated_at)
WHERE account_id = sqlc.arg(source_account_id);

-- name: MarkAccountMerged :execrows
-- 標記來源會員帳號已合併至目標帳號並清除 PIN，使其無法再透過快速登入存取。
UPDATE identity.accounts
SET merged_into = sqlc.arg(target_account_id),
    pin_hash = NULL
WHERE id = sqlc.arg(source_account_id)
  AND kind = 'MEMBER'
  AND merged_into IS NULL;

-- name: InsertMergeIntent :exec
-- 建立一次性帳號合併確認 token（僅儲存 SHA-256 雜湊）。
INSERT INTO identity.merge_intents (token_hash, source_account_id, target_account_id, expires_at)
VALUES (sqlc.arg(token_hash), sqlc.arg(source_account_id), sqlc.arg(target_account_id), sqlc.arg(expires_at));

-- name: FindMergeIntentByTokenHash :one
-- 依 token 雜湊無鎖查詢合併確認憑證，取得來源與目標帳號 ID。
SELECT token_hash, source_account_id, target_account_id, expires_at
FROM identity.merge_intents
WHERE token_hash = sqlc.arg(token_hash);

-- name: ConsumeMergeIntent :execrows
-- 一次性消費尚未過期的合併確認憑證，必須屬於目前目標帳號。
DELETE FROM identity.merge_intents
WHERE token_hash = sqlc.arg(token_hash)
  AND target_account_id = sqlc.arg(target_account_id)
  AND expires_at > sqlc.arg(now);

-- name: DeleteMergeIntentsForAccount :exec
-- 清除與已合併來源帳號相關的剩餘合併憑證。
DELETE FROM identity.merge_intents
WHERE source_account_id = sqlc.arg(account_id)
   OR target_account_id = sqlc.arg(account_id);

-- name: HasDiscordIdentity :one
SELECT EXISTS (
    SELECT 1 FROM identity.auth_identities
    WHERE account_id = sqlc.arg(account_id) AND provider = 'DISCORD'
);
