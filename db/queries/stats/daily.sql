-- 用途：每個台北日期僅保存第一筆成功寫入的在線峰值。

-- name: HasDailyStats :one
SELECT EXISTS (SELECT 1 FROM stats.daily_stats WHERE day = $1);

-- name: SaveDailyStats :exec
INSERT INTO stats.daily_stats (day, peak_online, peak_at)
VALUES ($1, $2, $3)
ON CONFLICT ON CONSTRAINT daily_stats_pk DO NOTHING;
