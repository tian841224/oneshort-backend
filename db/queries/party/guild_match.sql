-- 用途：查詢公會預約首領隊的既有席位與個人行事曆，包含手動建立的隊伍。

-- name: ListGuildBossAssignments :many
SELECT DISTINCT m.character_id::uuid AS character_id
FROM party.parties AS p
JOIN party.party_members AS m ON m.party_id = p.id
WHERE p.guild_id = sqlc.arg(guild_id)::uuid AND p.scope = 'GUILD'
  AND p.timing = 'SCHEDULED' AND p.type = 'BOSS' AND p.status IN ('RECRUITING', 'ACTIVE')
  AND p.scheduled_at >= sqlc.arg(start_at)::timestamptz AND p.scheduled_at < sqlc.arg(end_at)::timestamptz
  AND m.left_at IS NULL AND m.character_id IS NOT NULL
ORDER BY character_id;

-- name: ListAccountGuildSchedule :many
SELECT p.id AS party_id, c.id AS character_id, p.target_raid_id AS boss_id,
       p.scheduled_at::timestamptz AS scheduled_at, COALESCE(rt.name, p.target_custom_name)::text AS target_name,
       c.name AS character_name, c.code AS character_code
FROM party.parties AS p
JOIN party.party_members AS m ON m.party_id = p.id
JOIN identity.character_profiles_v AS c ON c.id = m.character_id
JOIN guild.active_members_v AS gm ON gm.guild_id = p.guild_id AND gm.account_id = c.account_id
LEFT JOIN catalog.raid_targets_v AS rt ON rt.id = p.target_raid_id
WHERE p.guild_id = sqlc.arg(guild_id)::uuid AND p.scope = 'GUILD'
  AND p.timing = 'SCHEDULED' AND p.type = 'BOSS' AND p.status IN ('RECRUITING', 'ACTIVE')
  AND p.scheduled_at >= sqlc.arg(start_at)::timestamptz AND p.scheduled_at < sqlc.arg(end_at)::timestamptz
  AND m.left_at IS NULL AND c.account_id = sqlc.arg(account_id) AND c.deleted_at IS NULL
ORDER BY p.scheduled_at, p.id, c.id;
