-- 用途：session 的解析、滑動延展與登出，以及帳號查詢。時間一律由程式以注入的 clock 傳入。

-- name: FindActiveSession :one
-- 依 token 雜湊找出仍有效的 session 與帳號資料；撤銷、過期，或帳號已結束訪客身分、已被合併的 session 查不到。
SELECT s.id, s.account_id, s.current_character_id, s.last_seen_at, s.expires_at,
       a.kind, a.is_admin
FROM identity.sessions AS s
JOIN identity.accounts AS a ON a.id = s.account_id
WHERE s.token_hash = sqlc.arg(token_hash)
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(now)
  AND a.guest_expired_at IS NULL
  AND a.merged_into IS NULL;

-- name: FindCurrentPrincipal :one
-- 在呼叫端的快照內重驗 session、帳號及權限。未選角或目前角色已不屬於帳號時不回傳角色。
SELECT s.id, s.account_id, c.id AS current_character_id, a.kind, a.is_admin
FROM identity.sessions AS s
JOIN identity.accounts AS a ON a.id = s.account_id
LEFT JOIN identity.characters AS c
    ON c.id = s.current_character_id AND c.account_id = s.account_id AND c.deleted_at IS NULL
WHERE s.id = sqlc.arg(session_id)
  AND s.account_id = sqlc.arg(account_id)
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(now)
  AND a.guest_expired_at IS NULL
  AND a.merged_into IS NULL;

-- name: ExtendSession :one
-- 滑動延展：只延展仍有效、未標記訪客過期，且上次活動早於 stale_before 的 session；
-- 新期限 = 依帳號種類的視窗，但不超過絕對上限（訪客沒有上限）。沒有更新時查不到列。
UPDATE identity.sessions AS s
SET last_seen_at = sqlc.arg(seen_at),
    expires_at = LEAST(
        CASE a.kind
            WHEN 'GUEST' THEN sqlc.arg(guest_expires_at)::timestamptz
            ELSE sqlc.arg(member_expires_at)::timestamptz
        END,
        COALESCE(s.absolute_expires_at, 'infinity'::timestamptz)
    )
FROM identity.accounts AS a
WHERE s.id = sqlc.arg(id)
  AND a.id = s.account_id
  AND a.guest_expired_at IS NULL
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(seen_at)
  AND s.last_seen_at < sqlc.arg(stale_before)
RETURNING a.kind, s.expires_at, s.absolute_expires_at;

-- name: FindSessionByTokenHash :one
-- 登出用：不論是否過期或撤銷都找得到。
SELECT id, account_id
FROM identity.sessions
WHERE token_hash = sqlc.arg(token_hash);

-- name: GetAccountKindForLogout :one
SELECT kind
FROM identity.accounts
WHERE id = sqlc.arg(id)
FOR NO KEY UPDATE;

-- name: GetChatAccountForNoKeyUpdate :one
-- 發言等候成員鎖時，入隊通知的外鍵檢查仍須能取得收件帳號的 KEY SHARE。
SELECT guest_expired_at, merged_into
FROM identity.accounts
WHERE id = sqlc.arg(id)
FOR NO KEY UPDATE;

-- name: CountMembers :one
SELECT count(*)
FROM identity.accounts
WHERE kind = 'MEMBER' AND merged_into IS NULL AND id <> sqlc.arg(telegram_admin_id)::uuid;

-- name: HasPlayerIdentity :one
-- 系統帳號不應有任何玩家資料，包括已停用的角色與已撤銷的 session。
SELECT (
    EXISTS (SELECT 1 FROM identity.auth_identities WHERE account_id = sqlc.arg(account_id)::uuid)
    OR EXISTS (SELECT 1 FROM identity.characters WHERE account_id = sqlc.arg(account_id)::uuid)
    OR EXISTS (SELECT 1 FROM identity.sessions WHERE account_id = sqlc.arg(account_id)::uuid)
)::boolean;

-- name: RevokeSession :execrows
UPDATE identity.sessions
SET revoked_at = sqlc.arg(revoked_at)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND revoked_at IS NULL;

-- name: ExpireGuestAccount :exec
-- 結束訪客身分時立即過期；已過期的不重寫時間。
UPDATE identity.accounts
SET guest_expired_at = sqlc.arg(expired_at)
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NULL;
