-- 用途：依名稱與啟用狀態列出管理端公會摘要，僅計入目前的會員帳號。

-- name: ListGuildsForAdmin :many
SELECT
    g.id, g.name, g.is_active, g.created_at, g.updated_at,
    (SELECT count(*) FILTER (WHERE EXISTS (
         SELECT 1 FROM identity.member_accounts_v AS a WHERE a.id = m.account_id
     )) FROM guild.guild_members AS m WHERE m.guild_id = g.id AND g.is_active)::integer AS member_count
FROM guild.guilds AS g
WHERE (sqlc.narg(q)::text IS NULL OR g.name ILIKE sqlc.narg(q)::text ESCAPE '\')
  AND (sqlc.narg(is_active)::boolean IS NULL OR g.is_active = sqlc.narg(is_active)::boolean)
  AND (g.created_at, g.id) < (COALESCE(sqlc.narg(after_created_at)::timestamptz, 'infinity'::timestamptz), sqlc.narg(after_id)::uuid)
ORDER BY g.created_at DESC, g.id DESC
LIMIT sqlc.arg(page_limit)::integer;
