-- 用途：統計全站進行中隊伍，列出包含隱藏隊伍與所有關團歷史的管理摘要。

-- name: CountActiveParties :one
SELECT count(*)
FROM party.parties
WHERE status <> 'CLOSED';

-- name: ListAdminParties :many
SELECT p.id, p.title, p.kind, p.type, COALESCE(rt.name, mp.name, p.target_custom_name)::text AS target_name,
       p.scope, p.guild_id, p.status, p.created_at, p.closed_at, p.close_reason
FROM party.parties AS p
LEFT JOIN catalog.raid_targets_v AS rt ON rt.id = p.target_raid_id
LEFT JOIN catalog.maps_v AS mp ON mp.id = p.target_map_id
WHERE (sqlc.narg(status)::text IS NULL OR p.status = sqlc.narg(status)::text)
  AND (sqlc.narg(guild_id)::uuid IS NULL OR p.guild_id = sqlc.narg(guild_id)::uuid)
  AND (p.created_at, p.id) < (COALESCE(sqlc.narg(after_created_at)::timestamptz, 'infinity'::timestamptz), sqlc.narg(after_id)::uuid)
ORDER BY p.created_at DESC, p.id DESC
LIMIT sqlc.arg(page_limit)::integer;
