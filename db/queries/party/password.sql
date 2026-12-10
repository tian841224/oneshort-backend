-- 用途：隊伍密碼驗證與檢視授權的查詢。授權是密碼驗證成功後的短效檢視權，不代表成員資格。

-- name: LockPartyPassword :one
-- 鎖住隊伍列並讀出密碼密文，避免驗證到一半密碼被改掉。
SELECT id, kind, scope, timing, status, requires_password, password_ciphertext
FROM party.parties
WHERE id = sqlc.arg(id)
FOR UPDATE;

-- name: UpsertPasswordGrant :exec
INSERT INTO party.party_password_grants (party_id, account_id, granted_at, expires_at)
VALUES (sqlc.arg(party_id), sqlc.arg(account_id), sqlc.arg(granted_at), sqlc.arg(expires_at))
ON CONFLICT (party_id, account_id) DO UPDATE
SET granted_at = EXCLUDED.granted_at, expires_at = EXCLUDED.expires_at;

-- name: DeleteExpiredPasswordGrants :execrows
-- 刪除已過期的授權；一次最多刪 batch_size 筆，呼叫端重複呼叫到回傳 0 為止。
DELETE FROM party.party_password_grants AS g
WHERE (g.party_id, g.account_id) IN (
    SELECT e.party_id, e.account_id
    FROM party.party_password_grants AS e
    WHERE e.expires_at <= sqlc.arg(now)
    LIMIT sqlc.arg(batch_size)
);
