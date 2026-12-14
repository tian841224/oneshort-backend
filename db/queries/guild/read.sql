-- 用途：guild 模組的唯讀查詢：詳情、幹部名單、成員職務檢查與公開公會列表（keyset 分頁）。
-- 成員顯示名稱一律即時 JOIN identity.character_profiles_v，不複製角色資料。

-- name: GetActiveGuild :one
SELECT
    g.id, g.name, g.description_html, g.icon_url, g.join_mode,
    g.capacity, g.min_level, g.created_by, g.created_at, g.updated_at,
    (SELECT count(*) FROM guild.guild_members AS gm WHERE gm.guild_id = g.id)::integer AS member_count
FROM guild.guilds AS g
WHERE g.id = sqlc.arg(id) AND g.is_active;

-- name: ListGuildOfficers :many
SELECT
    gm.account_id,
    gm.role,
    gm.joined_at,
    COALESCE(ch.name, '')::text AS display_name
FROM guild.guild_members AS gm
LEFT JOIN LATERAL (
    SELECT c.name
    FROM identity.character_profiles_v AS c
    WHERE c.account_id = gm.account_id AND c.deleted_at IS NULL
    ORDER BY c.is_primary DESC, c.level DESC, c.id ASC
    LIMIT 1
) AS ch ON true
WHERE gm.guild_id = sqlc.arg(guild_id) AND gm.role IN ('LEADER', 'OFFICER')
ORDER BY (gm.role = 'LEADER') DESC, gm.joined_at ASC, gm.account_id ASC;

-- name: FindActiveGuildMemberRole :one
SELECT gm.role
FROM guild.guild_members AS gm
JOIN guild.guilds AS g ON g.id = gm.guild_id
WHERE gm.guild_id = sqlc.arg(guild_id) AND gm.account_id = sqlc.arg(account_id) AND g.is_active;

-- name: ListActiveGuilds :many
SELECT
    g.id, g.name, g.description_html, g.icon_url, g.join_mode,
    g.capacity, g.min_level, g.created_at, g.updated_at,
    (SELECT count(*) FROM guild.guild_members AS gm WHERE gm.guild_id = g.id)::integer AS member_count
FROM guild.guilds AS g
WHERE g.is_active
  AND (sqlc.narg(q)::text IS NULL OR g.name ILIKE sqlc.narg(q)::text ESCAPE '\')
  AND (sqlc.narg(join_mode)::text IS NULL OR g.join_mode = sqlc.narg(join_mode)::text)
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL OR (g.created_at, g.id) < (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY g.created_at DESC, g.id DESC
LIMIT sqlc.arg(page_limit)::integer;
