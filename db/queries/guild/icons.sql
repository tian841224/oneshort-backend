-- 用途：鎖定公會後儲存或清除圖示，僅公開讀取啟用中的圖示。

-- name: PutGuildIcon :exec
INSERT INTO guild.guild_icons AS stored (guild_id, content_type, data)
VALUES (sqlc.arg(guild_id), sqlc.arg(content_type), sqlc.arg(data))
ON CONFLICT (guild_id) DO UPDATE
SET content_type = EXCLUDED.content_type, data = EXCLUDED.data
WHERE stored.version IS DISTINCT FROM EXCLUDED.version;

-- name: DeleteGuildIcon :exec
DELETE FROM guild.guild_icons WHERE guild_id = sqlc.arg(guild_id);

-- name: GetActiveGuildIcon :one
SELECT i.content_type, i.data
FROM guild.guild_icons AS i
JOIN guild.guilds AS p ON p.id = i.guild_id
WHERE i.guild_id = sqlc.arg(guild_id) AND p.is_active;
