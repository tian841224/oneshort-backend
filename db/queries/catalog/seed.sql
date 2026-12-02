-- catalog seed writes (used only by `oneshort seed-catalog`). Write naming:
-- Insert / Update / Upsert / Delete + entity. Set-based with one unnest() per column
-- (sqlc does not analyze multi-argument unnest): one statement per table.
-- Seeding never deletes rows; retire an entry by flagging it (is_hidden / is_enabled).

-- name: UpsertJobClasses :execrows
INSERT INTO catalog.job_classes (id, name)
SELECT unnest(sqlc.arg(ids)::smallint[]), unnest(sqlc.arg(names)::text[])
ON CONFLICT ON CONSTRAINT job_classes_pk DO UPDATE
SET name = EXCLUDED.name;

-- name: UpsertMaps :execrows
INSERT INTO catalog.maps (id, game_map_id, code, region, name, is_hidden, sort_order)
SELECT unnest(sqlc.arg(ids)::integer[]),
       unnest(sqlc.arg(game_map_ids)::integer[]),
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
    sort_order = EXCLUDED.sort_order;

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
    sort_order = EXCLUDED.sort_order;
