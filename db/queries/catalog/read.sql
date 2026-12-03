-- 用途：catalog 的讀取查詢（公開 API 的列表與其他模組用的單筆查詢）。
-- 命名：Get（一定存在）／Find（可能不存在）／List（多筆）／Count／Has（是否存在），見 docs/framework/13 §3。

-- name: ListMaps :many
SELECT id, game_map_id, code, region, name, is_hidden, sort_order
FROM catalog.maps
ORDER BY sort_order, id;

-- name: ListEnabledRaidTargets :many
SELECT id, kind, name, is_enabled, sort_order
FROM catalog.raid_targets
WHERE is_enabled
  AND (sqlc.narg(kind)::text IS NULL OR kind = sqlc.narg(kind)::text)
ORDER BY kind, sort_order, name;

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

-- 地圖名稱可能重複，取 sort_order 最小的一筆（docs/design/06 §1）。
-- name: FindMapByName :one
SELECT id, game_map_id, code, region, name, is_hidden, sort_order
FROM catalog.maps
WHERE name = $1
ORDER BY sort_order, id
LIMIT 1;

-- name: HasJobClass :one
SELECT EXISTS (SELECT 1 FROM catalog.job_classes WHERE id = $1);
