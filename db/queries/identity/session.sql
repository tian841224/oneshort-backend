-- 用途：重驗登入者的帳號狀態、結束訪客身分與帳號查詢。session 本身存在 Redis，時間一律由程式以注入的 clock 傳入。

-- name: FindCurrentPrincipal :one
-- 在呼叫端的快照內重驗帳號。帳號種類改變代表登入後已升級，舊身分不能沿用。
-- 未選角或角色已不屬於帳號時不回傳角色。
SELECT a.id, c.id AS current_character_id
FROM identity.accounts AS a
LEFT JOIN identity.characters AS c
    ON c.id = sqlc.arg(character_id) AND c.account_id = a.id AND c.deleted_at IS NULL
WHERE a.id = sqlc.arg(account_id)
  AND a.kind = sqlc.arg(kind)
  AND a.guest_expired_at IS NULL
  AND a.merged_into IS NULL;

-- name: GetAccountKindForLogout :one
SELECT kind
FROM identity.accounts
WHERE id = sqlc.arg(id)
FOR NO KEY UPDATE;

-- name: CountMembers :one
SELECT count(*)
FROM identity.accounts
WHERE kind = 'MEMBER' AND merged_into IS NULL;

-- name: ExpireGuestAccount :exec
-- 結束訪客身分時立即過期；已過期的不重寫時間。
UPDATE identity.accounts
SET guest_expired_at = sqlc.arg(expired_at)
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NULL;

-- name: FindLoginState :one
-- 建立 session 後重查帳號，找出登入交易提交後才寫入的封禁或 PIN 變更。
SELECT a.pin_hash,
       EXISTS (
           SELECT 1 FROM identity.unlifted_account_bans_v AS b
           WHERE b.account_id = a.id
             AND (b.banned_until IS NULL OR b.banned_until > sqlc.arg(now)::timestamptz)
       )::boolean AS banned
FROM identity.accounts AS a
WHERE a.id = sqlc.arg(account_id)
  AND a.kind = 'MEMBER'
  AND a.merged_into IS NULL;
