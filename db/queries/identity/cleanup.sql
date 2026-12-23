-- 用途：identity 排程清理的 SQL 查詢與批次刪除，包含訪客過期掃描、訪客清除與過期的 Discord 升級授權清除。
-- 時間一律由程式以注入的 clock 傳入。

-- name: ListGuestExpiryCandidates :many
-- 列出可能要結束的訪客，是否仍有有效 session 由呼叫端查 Redis。剛建立的帳號可能還沒寫入 session，不列入。
-- 已標記過期但隊伍資格尚未清除的訪客也要處理。
-- 兩種訪客分開查詢，各自使用未過期與已過期訪客的部分索引，合併後再依 ID 取一批。
SELECT candidates.id
FROM (
    (
        SELECT a.id
        FROM identity.accounts AS a
        WHERE a.kind = 'GUEST'
          AND a.guest_expired_at IS NULL
          AND a.created_at <= sqlc.arg(created_before)
          AND a.id > sqlc.arg(after_id)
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

-- name: DeleteExpiredDiscordUpgradesBatch :execrows
WITH target AS (
    SELECT t.session_id
    FROM identity.pending_discord_upgrades AS t
    WHERE t.expires_at <= sqlc.arg(cutoff)
    ORDER BY t.expires_at
    LIMIT sqlc.arg(batch_limit)::integer
    FOR UPDATE SKIP LOCKED
)
DELETE FROM identity.pending_discord_upgrades AS p
USING target
WHERE p.session_id = target.session_id;
