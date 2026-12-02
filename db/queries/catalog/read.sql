-- catalog read queries. Naming: Get (one, must exist) / Find (one, may be absent) /
-- List (many) / Count / Has (boolean). See docs/framework/02 §3.

-- name: ListVisibleMaps :many
SELECT id, game_map_id, code, region, name, is_hidden, sort_order
FROM catalog.maps
WHERE NOT is_hidden
ORDER BY sort_order, id;

-- name: ListEnabledRaidTargets :many
SELECT id, kind, name, is_enabled, sort_order
FROM catalog.raid_targets
WHERE is_enabled
  AND (sqlc.narg(kind)::text IS NULL OR kind = sqlc.narg(kind)::text)
ORDER BY sort_order, name;

-- name: ListJobClasses :many
SELECT id, name
FROM catalog.job_classes
ORDER BY id;

-- name: FindRaidTarget :one
SELECT id, kind, name, is_enabled, sort_order
FROM catalog.raid_targets
WHERE id = $1;

-- name: FindRaidTargetByName :one
SELECT id, kind, name, is_enabled, sort_order
FROM catalog.raid_targets
WHERE name = $1;

-- name: FindMap :one
SELECT id, game_map_id, code, region, name, is_hidden, sort_order
FROM catalog.maps
WHERE id = $1;

-- Map names may repeat across regions; the first by sort order wins (same as the old system).
-- name: FindMapByName :one
SELECT id, game_map_id, code, region, name, is_hidden, sort_order
FROM catalog.maps
WHERE name = $1
ORDER BY sort_order, id
LIMIT 1;

-- name: HasJobClass :one
SELECT EXISTS (SELECT 1 FROM catalog.job_classes WHERE id = $1);
