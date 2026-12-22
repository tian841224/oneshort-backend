-- 用途：guild 模組的唯讀查詢：詳情、幹部名單、成員職務檢查與公開公會列表（keyset 分頁）。
-- 成員顯示名稱一律即時 JOIN identity.character_profiles_v，不複製角色資料。

-- name: GetActiveGuild :one
SELECT
    g.id, g.name, g.description_html, i.version AS icon_version, g.join_mode,
    g.capacity, g.min_level, g.created_by, g.created_at, g.updated_at,
    (SELECT count(*) FROM guild.active_members_v AS gm WHERE gm.guild_id = g.id)::integer AS member_count
FROM guild.guilds AS g
LEFT JOIN guild.guild_icons AS i ON i.guild_id = g.id
WHERE g.id = sqlc.arg(id) AND g.is_active;

-- name: ListGuildOfficers :many
SELECT
    gm.account_id,
    gm.role,
    gm.joined_at,
    COALESCE(ch.name, '')::text AS display_name, ch.player_code
FROM guild.guild_members AS gm
JOIN identity.member_accounts_v AS a ON a.id = gm.account_id
LEFT JOIN LATERAL (
    SELECT c.name, c.player_code
    FROM identity.character_profiles_v AS c
    WHERE c.account_id = gm.account_id AND c.deleted_at IS NULL
    ORDER BY c.is_primary DESC, c.level DESC, c.created_at, c.id
    LIMIT 1
) AS ch ON true
WHERE gm.guild_id = sqlc.arg(guild_id) AND gm.role IN ('LEADER', 'OFFICER')
ORDER BY (gm.role = 'LEADER') DESC, gm.joined_at ASC, gm.account_id ASC;

-- name: FindActiveGuildMemberRole :one
SELECT gm.role
FROM guild.active_members_v AS gm
WHERE gm.guild_id = sqlc.arg(guild_id) AND gm.account_id = sqlc.arg(account_id);

-- name: ListActiveGuilds :many
-- 將會員資格放在聚合的 FILTER，避免分頁中每個公會都重新掃描整個帳號表。
SELECT
    g.id, g.name, g.description_html, i.version AS icon_version, g.join_mode,
    g.capacity, g.min_level, g.created_at, g.updated_at,
    (SELECT count(*) FILTER (WHERE EXISTS (
         SELECT 1 FROM identity.member_accounts_v AS a WHERE a.id = m.account_id
     )) FROM guild.guild_members AS m WHERE m.guild_id = g.id)::integer AS member_count
FROM guild.guilds AS g
LEFT JOIN guild.guild_icons AS i ON i.guild_id = g.id
WHERE g.is_active
  AND (sqlc.narg(q)::text IS NULL OR g.name ILIKE sqlc.narg(q)::text ESCAPE '\')
  AND (sqlc.narg(join_mode)::text IS NULL OR g.join_mode = sqlc.narg(join_mode)::text)
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL OR (g.created_at, g.id) < (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY g.created_at DESC, g.id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: ListMyGuilds :many
SELECT
    g.id, g.name, g.description_html, i.version AS icon_version, g.join_mode,
    g.capacity, g.min_level, g.created_at, g.updated_at, gm.role, gm.joined_at,
    (SELECT count(*) FILTER (WHERE EXISTS (
         SELECT 1 FROM identity.member_accounts_v AS a WHERE a.id = m.account_id
     )) FROM guild.guild_members AS m WHERE m.guild_id = g.id)::integer AS member_count
FROM guild.guild_members AS gm
JOIN guild.guilds AS g ON g.id = gm.guild_id
LEFT JOIN guild.guild_icons AS i ON i.guild_id = g.id
JOIN identity.member_accounts_v AS owner ON owner.id = gm.account_id
WHERE gm.account_id = sqlc.arg(account_id) AND g.is_active
  AND (sqlc.narg(after_at)::timestamptz IS NULL OR (gm.joined_at, gm.guild_id) < (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY gm.joined_at DESC, gm.guild_id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: ListGuildMembers :many
SELECT gm.account_id, gm.role, gm.joined_at, COALESCE(ch.name, '')::text AS display_name, ch.player_code
FROM guild.guild_members AS gm
JOIN identity.member_accounts_v AS a ON a.id = gm.account_id
LEFT JOIN LATERAL (
    SELECT c.name, c.player_code
    FROM identity.character_profiles_v AS c
    WHERE c.account_id = gm.account_id AND c.deleted_at IS NULL
    ORDER BY c.is_primary DESC, c.level DESC, c.created_at, c.id
    LIMIT 1
) AS ch ON true
WHERE gm.guild_id = sqlc.arg(guild_id)
  AND (sqlc.narg(after_at)::timestamptz IS NULL OR (gm.joined_at, gm.account_id) < (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY gm.joined_at DESC, gm.account_id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: ListPendingGuildJoinRequests :many
SELECT r.id, r.account_id, r.created_at, COALESCE(ch.name, '')::text AS display_name, ch.player_code
FROM guild.guild_join_requests AS r
LEFT JOIN LATERAL (
    SELECT c.name, c.player_code
    FROM identity.character_profiles_v AS c
    WHERE c.account_id = r.account_id AND c.deleted_at IS NULL
    ORDER BY c.is_primary DESC, c.level DESC, c.created_at, c.id
    LIMIT 1
) AS ch ON true
WHERE r.guild_id = sqlc.arg(guild_id) AND r.status = 'PENDING'
  AND (sqlc.narg(after_at)::timestamptz IS NULL OR (r.created_at, r.id) < (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY r.created_at DESC, r.id DESC
LIMIT sqlc.arg(page_limit)::integer;
