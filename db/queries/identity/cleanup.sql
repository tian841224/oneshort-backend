-- 用途：identity 排程清理的 SQL 查詢與批次刪除，包含訪客過期掃描、訪客清除、過期與撤銷 session 清除，
-- 以及過期帳號合併憑證清除。時間一律由程式以注入的 clock 傳入。

-- name: ListGuestExpiryCandidates :many
-- 依主鍵游標分批查出尚未標記過期、且沒有任何有效 session 的訪客帳號。
SELECT a.id
FROM identity.accounts AS a
WHERE a.kind = 'GUEST'
  AND a.guest_expired_at IS NULL
  AND a.id > sqlc.arg(after_id)
  AND NOT EXISTS (
      SELECT 1
      FROM identity.sessions AS s
      WHERE s.account_id = a.id
        AND s.revoked_at IS NULL
        AND s.expires_at > sqlc.arg(now)
  )
ORDER BY a.id ASC
LIMIT sqlc.arg(batch_limit)::integer;

-- name: LockGuestForExpiry :one
-- 以 FOR UPDATE SKIP LOCKED 鎖定尚未標記過期的訪客帳號，避免與其他交易互相阻塞。
SELECT id
FROM identity.accounts
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NULL
FOR UPDATE SKIP LOCKED;

-- name: HasActiveSessionForAccount :one
-- 在交易內重驗指定帳號是否仍有尚未過期且未撤銷的 session。
SELECT EXISTS (
    SELECT 1
    FROM identity.sessions
    WHERE account_id = sqlc.arg(account_id)
      AND revoked_at IS NULL
      AND expires_at > sqlc.arg(now)
)::boolean;

-- name: ListGuestPurgeCandidates :many
-- 依主鍵游標分批查出已標記過期的訪客帳號。
SELECT id
FROM identity.accounts
WHERE kind = 'GUEST'
  AND guest_expired_at IS NOT NULL
  AND id > sqlc.arg(after_id)
ORDER BY id ASC
LIMIT sqlc.arg(batch_limit)::integer;

-- name: LockGuestForPurge :one
-- 以 FOR UPDATE SKIP LOCKED 鎖定已過期的訪客帳號，準備刪除。
SELECT id
FROM identity.accounts
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NOT NULL
FOR UPDATE SKIP LOCKED;

-- name: DeleteExpiredGuestAccount :execrows
-- 刪除已過期的訪客帳號，角色與 session 會隨外鍵連帶清除。
DELETE FROM identity.accounts
WHERE id = sqlc.arg(id)
  AND kind = 'GUEST'
  AND guest_expired_at IS NOT NULL;

-- name: DeleteExpiredSessionsBatch :execrows
-- 以 FOR UPDATE SKIP LOCKED 分批刪除已過期超過保留期的 session。
WITH target AS (
    SELECT t.id
    FROM identity.sessions AS t
    WHERE t.expires_at <= sqlc.arg(cutoff)
    ORDER BY t.expires_at ASC
    LIMIT sqlc.arg(batch_limit)::integer
    FOR UPDATE OF t SKIP LOCKED
)
DELETE FROM identity.sessions AS s
USING target
WHERE s.id = target.id;

-- name: DeleteRevokedSessionsBatch :execrows
-- 以 FOR UPDATE SKIP LOCKED 分批刪除已撤銷超過保留期的 session。
WITH target AS (
    SELECT t.id
    FROM identity.sessions AS t
    WHERE t.revoked_at IS NOT NULL
      AND t.revoked_at <= sqlc.arg(cutoff)
    ORDER BY t.revoked_at ASC
    LIMIT sqlc.arg(batch_limit)::integer
    FOR UPDATE OF t SKIP LOCKED
)
DELETE FROM identity.sessions AS s
USING target
WHERE s.id = target.id;

-- name: DeleteExpiredMergeIntentsBatch :execrows
-- 以 FOR UPDATE SKIP LOCKED 分批刪除已過期的一次性帳號合併憑證。
WITH target AS (
    SELECT t.token_hash
    FROM identity.merge_intents AS t
    WHERE t.expires_at <= sqlc.arg(now)
    ORDER BY t.expires_at ASC
    LIMIT sqlc.arg(batch_limit)::integer
    FOR UPDATE OF t SKIP LOCKED
)
DELETE FROM identity.merge_intents AS m
USING target
WHERE m.token_hash = target.token_hash;
