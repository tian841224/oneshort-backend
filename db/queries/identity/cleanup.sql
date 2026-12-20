-- 用途：identity 排程清理的 SQL 查詢與批次刪除，包含訪客過期掃描、訪客清除、過期與撤銷 session 清除，
-- 以及過期帳號合併憑證清除。時間一律由程式以注入的 clock 傳入。

-- name: ListGuestExpiryCandidates :many
-- 無有效 session 才能過期。已標記過期但隊伍資格尚未清除的訪客也要處理。
-- 兩種訪客分開查詢，各自使用未過期與已過期訪客的部分索引，合併後再依 ID 取一批。
SELECT candidates.id
FROM (
    (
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
        LIMIT sqlc.arg(batch_limit)::integer
    )
    UNION ALL
    (
        SELECT a.id
        FROM identity.accounts AS a
        WHERE a.kind = 'GUEST'
          AND a.guest_expired_at IS NOT NULL
          AND a.id > sqlc.arg(after_id)
          AND EXISTS (SELECT 1 FROM party.guest_activity_v AS g WHERE g.account_id = a.id)
          AND NOT EXISTS (
              SELECT 1
              FROM identity.sessions AS s
              WHERE s.account_id = a.id
                AND s.revoked_at IS NULL
                AND s.expires_at > sqlc.arg(now)
          )
        ORDER BY a.id ASC
        LIMIT sqlc.arg(batch_limit)::integer
    )
) AS candidates
ORDER BY candidates.id ASC
LIMIT sqlc.arg(batch_limit)::integer;

-- name: LockGuestForExpiry :one
-- 允許持有隊伍鎖的交易完成通知外鍵檢查。
SELECT a.id
FROM identity.accounts AS a
WHERE a.id = sqlc.arg(id)
  AND a.kind = 'GUEST'
  AND (a.guest_expired_at IS NULL OR EXISTS (
      SELECT 1 FROM party.guest_activity_v AS g WHERE g.account_id = a.id
  ))
FOR NO KEY UPDATE OF a SKIP LOCKED;

-- name: ListUnrevokedSessionsByAccountForUpdate :many
-- 依主鍵升序鎖定指定帳號尚未撤銷的 session，避免與延長效期的並發交易產生寫入偏斜。
SELECT id, expires_at
FROM identity.sessions
WHERE account_id = sqlc.arg(account_id)
  AND revoked_at IS NULL
ORDER BY id ASC
FOR UPDATE;

-- name: ListGuestPurgeCandidates :many
-- 已離隊的訪客也要等所有參與過的隊伍都超過保留期限。
SELECT a.id
FROM identity.accounts AS a
WHERE a.kind = 'GUEST'
  AND a.guest_expired_at IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM party.guest_activity_v AS g WHERE g.account_id = a.id)
  AND a.id > sqlc.arg(after_id)
  AND NOT EXISTS (
      SELECT 1 FROM identity.characters AS c
      JOIN party.character_participation_v AS p ON p.character_id = c.id
      WHERE c.account_id = a.id AND (p.closed_at IS NULL OR p.closed_at >= sqlc.arg(closed_since)::timestamptz)
  )
ORDER BY a.id ASC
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
-- 取得帳號鎖後再次檢查，避免連帶刪除保留中的關團名單。
DELETE FROM identity.accounts AS a
WHERE a.id = sqlc.arg(id)
  AND a.kind = 'GUEST'
  AND a.guest_expired_at IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM party.guest_activity_v AS g WHERE g.account_id = a.id)
  AND NOT EXISTS (
      SELECT 1 FROM identity.characters AS c
      JOIN party.character_participation_v AS p ON p.character_id = c.id
      WHERE c.account_id = a.id AND (p.closed_at IS NULL OR p.closed_at >= sqlc.arg(closed_since)::timestamptz)
  );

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
