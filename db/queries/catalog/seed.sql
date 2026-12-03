-- 用途：`oneshort seed-catalog` 寫入參照資料用的 upsert，每張表一條批次 SQL。
-- 每個欄位一個陣列參數再 unnest（sqlc 不支援多參數的 unnest）。
-- seed 只新增或更新、從不刪除：要下架某筆資料時改 is_hidden／is_enabled（docs/catalog/README §6）。

-- name: UpsertJobClasses :execrows
INSERT INTO catalog.job_classes (id, name)
SELECT unnest(sqlc.arg(ids)::smallint[]), unnest(sqlc.arg(names)::text[])
ON CONFLICT ON CONSTRAINT job_classes_pk DO UPDATE
SET name = EXCLUDED.name
WHERE catalog.job_classes.name IS DISTINCT FROM EXCLUDED.name;

-- game_map_ids 用 0 代表「沒有遊戲地圖 ID」，寫入時轉成 NULL（真正的遊戲地圖 ID 都大於 0，由 domain 檢查）。
-- name: UpsertMaps :execrows
INSERT INTO catalog.maps (id, game_map_id, code, region, name, is_hidden, sort_order)
SELECT unnest(sqlc.arg(ids)::integer[]),
       NULLIF(unnest(sqlc.arg(game_map_ids)::integer[]), 0),
       unnest(sqlc.arg(codes)::text[]),
       unnest(sqlc.arg(regions)::text[]),
       unnest(sqlc.arg(names)::text[]),
       unnest(sqlc.arg(hidden)::boolean[]),
       unnest(sqlc.arg(sort_orders)::integer[])
ON CONFLICT ON CONSTRAINT maps_pk DO UPDATE
SET game_map_id = EXCLUDED.game_map_id,
    code = EXCLUDED.code,
    region = EXCLUDED.region,
    name = EXCLUDED.name,
    is_hidden = EXCLUDED.is_hidden,
    sort_order = EXCLUDED.sort_order
WHERE (catalog.maps.game_map_id, catalog.maps.code, catalog.maps.region, catalog.maps.name,
       catalog.maps.is_hidden, catalog.maps.sort_order)
      IS DISTINCT FROM
      (EXCLUDED.game_map_id, EXCLUDED.code, EXCLUDED.region, EXCLUDED.name,
       EXCLUDED.is_hidden, EXCLUDED.sort_order);

-- name: UpsertRaidTargets :execrows
INSERT INTO catalog.raid_targets (id, kind, name, is_enabled, sort_order)
SELECT unnest(sqlc.arg(ids)::uuid[]),
       unnest(sqlc.arg(kinds)::text[]),
       unnest(sqlc.arg(names)::text[]),
       unnest(sqlc.arg(enabled)::boolean[]),
       unnest(sqlc.arg(sort_orders)::smallint[])
ON CONFLICT ON CONSTRAINT raid_targets_pk DO UPDATE
SET kind = EXCLUDED.kind,
    name = EXCLUDED.name,
    is_enabled = EXCLUDED.is_enabled,
    sort_order = EXCLUDED.sort_order
WHERE (catalog.raid_targets.kind, catalog.raid_targets.name,
       catalog.raid_targets.is_enabled, catalog.raid_targets.sort_order)
      IS DISTINCT FROM
      (EXCLUDED.kind, EXCLUDED.name, EXCLUDED.is_enabled, EXCLUDED.sort_order);
