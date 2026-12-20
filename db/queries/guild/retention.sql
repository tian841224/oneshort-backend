-- 用途：隊伍刪除前移除配對對照，並每日清除沒有任何隊伍指向且超過保留期限的配對紀錄。

-- name: DeleteMatchRunPartyLinks :exec
-- 對照以 RESTRICT 外鍵指向隊伍，必須先於隊伍刪除。
DELETE FROM guild.guild_match_run_parties WHERE party_id = ANY(sqlc.arg(party_ids)::uuid[]);

-- name: DeleteExpiredMatchRuns :execrows
-- 已生成的紀錄在沒有任何隊伍指向時刪除，也就是最後一支隊伍關團滿保留期限之後；
-- 隊伍刪除前一定先刪對照，且隊伍的來源外鍵為 RESTRICT，所以沒有對照就沒有隊伍引用。
-- 草案與取消紀錄沒有生成或取消時間，以週期結束（週期起點加一個週期）滿保留期限為準。
-- 先鎖定固定數量的紀錄，再依主鍵刪除；刪除時再核對一次條件。
DELETE FROM guild.guild_match_runs AS r
WHERE r.id = ANY(ARRAY(
    SELECT c.id FROM guild.guild_match_runs AS c
    WHERE (c.status = 'GENERATED' AND NOT EXISTS (SELECT 1 FROM guild.guild_match_run_parties AS rp WHERE rp.run_id = c.id))
       OR (c.status <> 'GENERATED' AND c.cycle_start <= sqlc.arg(cycle_start_cutoff)::timestamptz)
    LIMIT sqlc.arg(batch_size)::integer
    FOR UPDATE OF c SKIP LOCKED
))
  AND ((r.status = 'GENERATED' AND NOT EXISTS (SELECT 1 FROM guild.guild_match_run_parties AS rp WHERE rp.run_id = r.id))
       OR (r.status <> 'GENERATED' AND r.cycle_start <= sqlc.arg(cycle_start_cutoff)::timestamptz));
