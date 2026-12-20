-- 用途：每日清除結束超過保留期限的封禁紀錄。

-- name: DeleteExpiredBans :execrows
-- 兩個條件分別對應兩個部分索引。永久封禁（沒有解除也沒有期限）與仍有效的封禁都不符合。
DELETE FROM identity.bans
WHERE id = ANY(ARRAY(
    SELECT b.id FROM identity.bans AS b
    WHERE (b.lifted_at IS NOT NULL AND b.lifted_at <= sqlc.arg(cutoff)::timestamptz)
       OR (b.lifted_at IS NULL AND b.banned_until IS NOT NULL AND b.banned_until <= sqlc.arg(cutoff)::timestamptz)
    LIMIT sqlc.arg(batch_size)::integer
    FOR UPDATE SKIP LOCKED
));
