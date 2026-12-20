-- 用途：每日清除已關閉超過保留期限的整支隊伍。

-- name: LockExpiredClosedParties :many
-- 先鎖隊伍列再刪除，略過其他交易正在處理的隊伍；鎖定後依最新資料重驗條件。
SELECT id FROM party.parties
WHERE status = 'CLOSED' AND closed_at <= sqlc.arg(cutoff)::timestamptz
ORDER BY closed_at, id
LIMIT sqlc.arg(batch_size)::integer
FOR UPDATE SKIP LOCKED;

-- name: DeleteClosedParties :execrows
-- 席位、成員、申請、看房紀錄、密碼授權與示範隊伍對照由外鍵連帶刪除。
DELETE FROM party.parties
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND status = 'CLOSED' AND closed_at <= sqlc.arg(cutoff)::timestamptz;
