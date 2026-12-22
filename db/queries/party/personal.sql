-- 用途：以申請角色目前的帳號歸屬列出自己的待審申請，包含已停用的角色與隱藏隊伍。

-- name: ListMyApplications :many
SELECT a.id, a.party_id, a.character_id, a.preferred_slot_id, a.status, a.created_at, a.decided_at,
       p.kind, p.scope, p.guild_id, p.timing, p.scheduled_at, p.type,
       COALESCE(rt.name, mp.name, p.target_custom_name)::text AS target_name,
       p.title, p.channel, p.requires_password, p.requires_approval, p.allow_unlinked,
       p.status AS party_status, p.active_until, p.revision, p.created_at AS party_created_at,
       (SELECT count(*) FROM party.party_slots AS s WHERE s.party_id = p.id)::integer AS slot_count,
       (SELECT count(*) FROM party.party_members AS m WHERE m.party_id = p.id AND m.left_at IS NULL)::integer AS member_count,
       lc.id AS leader_id, lc.name AS leader_name, lc.player_code AS leader_player_code, lc.job_class_id AS leader_job_class_id, lc.level AS leader_level
FROM party.party_applications AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
JOIN party.parties AS p ON p.id = a.party_id
LEFT JOIN guild.active_members_v AS gm ON gm.guild_id = p.guild_id AND gm.account_id = c.account_id
LEFT JOIN catalog.raid_targets_v AS rt ON rt.id = p.target_raid_id
LEFT JOIN catalog.maps_v AS mp ON mp.id = p.target_map_id
LEFT JOIN party.party_members AS leader ON leader.party_id = p.id AND leader.role = 'LEADER' AND leader.left_at IS NULL
LEFT JOIN identity.character_profiles_v AS lc ON lc.id = leader.character_id
    AND (p.scope = 'PUBLIC' OR (lc.account_kind = 'MEMBER' AND lc.deleted_at IS NULL))
WHERE c.account_id = sqlc.arg(account_id) AND a.status = 'PENDING'
  AND (p.scope = 'PUBLIC' OR (c.account_kind = 'MEMBER' AND gm.account_id IS NOT NULL))
  AND (sqlc.narg(party_id)::uuid IS NULL OR a.party_id = sqlc.narg(party_id)::uuid)
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL OR (a.created_at, a.id) < (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY a.created_at DESC, a.id DESC
LIMIT sqlc.arg(page_limit)::integer;
