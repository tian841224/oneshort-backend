-- 用途：讀寫公會 BOSS 設定、角色配對偏好、每週參與確認，以及查詢配對候選名單。
-- 跨模組讀取一律透過公開的 *_v view，不直接查詢其他模組的底層資料表。

-- name: GetGuildDiscordRequirement :one
SELECT require_discord FROM guild.guilds WHERE id = sqlc.arg(guild_id) AND is_active;

-- name: UpdateGuildDiscordRequirement :exec
UPDATE guild.guilds SET require_discord = sqlc.arg(require_discord), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(guild_id) AND is_active;

-- name: ListGuildBossConfigs :many
SELECT
    bc.guild_id,
    bc.raid_target_id,
    rt.name AS raid_target_name,
    (rt.kind = 'BOSS' AND rt.is_enabled)::boolean AS catalog_enabled,
    bc.max_members,
    bc.min_level,
    bc.job_slots,
    bc.enabled,
    bc.updated_at
FROM guild.guild_boss_configs AS bc
JOIN catalog.raid_targets_v AS rt ON rt.id = bc.raid_target_id
WHERE bc.guild_id = sqlc.arg(guild_id)
ORDER BY rt.sort_order ASC, bc.raid_target_id ASC;

-- name: ListEnabledCatalogBossIDs :many
SELECT id
FROM catalog.raid_targets_v
WHERE kind = 'BOSS' AND is_enabled;

-- name: ListCatalogJobClassIDs :many
SELECT id
FROM catalog.job_classes_v;

-- name: ListEnabledGuildBossIDs :many
SELECT bc.raid_target_id
FROM guild.guild_boss_configs AS bc
JOIN catalog.raid_targets_v AS rt ON rt.id = bc.raid_target_id
WHERE bc.guild_id = sqlc.arg(guild_id)
  AND bc.enabled
  AND rt.kind = 'BOSS'
  AND rt.is_enabled;

-- name: DeleteGuildBossConfigs :exec
DELETE FROM guild.guild_boss_configs
WHERE guild_id = sqlc.arg(guild_id);

-- name: InsertGuildBossConfig :exec
INSERT INTO guild.guild_boss_configs (
    guild_id, raid_target_id, max_members, min_level, job_slots, enabled, updated_at
) VALUES (
    sqlc.arg(guild_id), sqlc.arg(raid_target_id), sqlc.arg(max_members),
    sqlc.arg(min_level), sqlc.arg(job_slots), sqlc.arg(enabled), sqlc.arg(updated_at)
);

-- name: ListAccountGuildPreferences :many
SELECT
    p.character_id,
    c.name AS character_name,
    c.code AS character_code,
    c.job_class_id,
    c.level,
    p.boss_ids,
    p.time_slots::text AS time_slots,
    p.auto_schedule,
    (wp.character_id IS NOT NULL)::boolean AS confirmed_this_week,
    p.updated_at
FROM guild.guild_member_preferences AS p
JOIN identity.character_profiles_v AS c ON c.id = p.character_id
LEFT JOIN guild.guild_weekly_participations AS wp
    ON wp.guild_id = p.guild_id AND wp.character_id = p.character_id AND wp.cycle_start = sqlc.arg(cycle_start)::timestamptz
WHERE p.guild_id = sqlc.arg(guild_id)
  AND c.account_id = sqlc.arg(account_id)
  AND c.deleted_at IS NULL
ORDER BY c.is_primary DESC, c.level DESC, c.created_at ASC, c.id ASC;

-- name: ListAccountActiveCharacterIDs :many
SELECT id
FROM identity.character_profiles_v
WHERE account_id = sqlc.arg(account_id) AND deleted_at IS NULL
ORDER BY id ASC;

-- name: DeleteAccountGuildPreferences :exec
DELETE FROM guild.guild_member_preferences AS p
USING identity.character_profiles_v AS c
WHERE p.guild_id = sqlc.arg(guild_id)
  AND c.id = p.character_id
  AND c.account_id = sqlc.arg(account_id)
  AND c.deleted_at IS NULL;

-- name: DeleteAccountGuildCycleParticipations :exec
DELETE FROM guild.guild_weekly_participations AS wp
USING identity.character_profiles_v AS c
WHERE wp.guild_id = sqlc.arg(guild_id)
  AND wp.cycle_start = sqlc.arg(cycle_start)::timestamptz
  AND c.id = wp.character_id
  AND c.account_id = sqlc.arg(account_id)
  AND c.deleted_at IS NULL;

-- name: InsertGuildMemberPreference :exec
INSERT INTO guild.guild_member_preferences (
    guild_id, character_id, boss_ids, time_slots, auto_schedule, updated_at
) VALUES (
    sqlc.arg(guild_id), sqlc.arg(character_id), sqlc.arg(boss_ids)::uuid[],
    sqlc.arg(time_slots)::text::bit(336), sqlc.arg(auto_schedule), sqlc.arg(updated_at)
);

-- name: InsertGuildWeeklyParticipation :exec
INSERT INTO guild.guild_weekly_participations (
    guild_id, character_id, cycle_start, confirmed_at
) VALUES (
    sqlc.arg(guild_id), sqlc.arg(character_id), sqlc.arg(cycle_start)::timestamptz, sqlc.arg(confirmed_at)
);

-- name: DeleteMemberWeeklyParticipations :exec
DELETE FROM guild.guild_weekly_participations AS wp
USING identity.character_profiles_v AS c
WHERE wp.guild_id = ANY(sqlc.arg(guild_ids)::uuid[])
  AND c.id = wp.character_id
  AND c.account_id = sqlc.arg(account_id);

-- name: DeleteAllGuildWeeklyParticipations :exec
DELETE FROM guild.guild_weekly_participations
WHERE guild_id = sqlc.arg(guild_id);

-- name: ListGuildMatchCandidates :many
SELECT
    c.account_id,
    gm.role AS member_role,
    p.character_id,
    c.name AS character_name,
    c.code AS character_code,
    c.job_class_id,
    c.level,
    p.boss_ids,
    p.time_slots::text AS time_slots,
    p.auto_schedule,
    (wp.character_id IS NOT NULL)::boolean AS confirmed_this_week,
    p.updated_at
FROM guild.guild_member_preferences AS p
JOIN identity.character_profiles_v AS c ON c.id = p.character_id
JOIN guild.active_members_v AS gm ON gm.guild_id = p.guild_id AND gm.account_id = c.account_id
LEFT JOIN guild.guild_weekly_participations AS wp
    ON wp.guild_id = p.guild_id AND wp.character_id = p.character_id AND wp.cycle_start = sqlc.arg(cycle_start)::timestamptz
WHERE p.guild_id = sqlc.arg(guild_id)
  AND c.deleted_at IS NULL
  AND (sqlc.narg(boss_id)::uuid IS NULL OR sqlc.narg(boss_id)::uuid = ANY(p.boss_ids))
ORDER BY c.account_id ASC, c.is_primary DESC, c.level DESC, c.created_at ASC, c.id ASC;
