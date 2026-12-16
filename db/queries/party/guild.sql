-- 用途：公會隊伍的資格預查，及公會離會、降職與解散時的隊伍處理。

-- name: FindPartyGuildRole :one
SELECT role FROM guild.active_members_v
WHERE guild_id = sqlc.arg(guild_id) AND account_id = sqlc.arg(account_id);

-- name: ListGuildPartyManagers :many
SELECT account_id FROM guild.active_members_v
WHERE guild_id = sqlc.arg(guild_id) AND role IN ('LEADER', 'OFFICER')
ORDER BY account_id;

-- name: ListGuildManagementRooms :many
-- 在隊的幹部降職後仍可依在隊資格收取更新。
SELECT p.id FROM party.parties AS p
WHERE p.guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND p.status <> 'CLOSED'
  AND NOT EXISTS (
      SELECT 1 FROM party.party_members AS m
      JOIN identity.character_profiles_v AS c ON c.id = m.character_id
      WHERE m.party_id = p.id AND m.left_at IS NULL AND c.account_id = sqlc.arg(account_id)
  )
ORDER BY p.id;

-- name: ListOpenGuildParties :many
SELECT id FROM party.parties
WHERE guild_id = sqlc.arg(guild_id)::uuid AND status <> 'CLOSED'
ORDER BY id;

-- name: ListGuildDepartureParties :many
-- 帳號可能有多個角色在不同預約隊伍，也可能只有待審申請或密碼授權。
SELECT p.id
FROM party.parties AS p
JOIN (
    SELECT m.party_id FROM party.party_members AS m
    JOIN identity.character_profiles_v AS c ON c.id = m.character_id
    WHERE c.account_id = sqlc.arg(account_id) AND m.left_at IS NULL
    UNION
    SELECT a.party_id FROM party.party_applications AS a
    JOIN identity.character_profiles_v AS c ON c.id = a.character_id
    WHERE c.account_id = sqlc.arg(account_id) AND a.status = 'PENDING'
    UNION
    SELECT g.party_id FROM party.party_password_grants AS g WHERE g.account_id = sqlc.arg(account_id)
) AS affected ON affected.party_id = p.id
WHERE p.guild_id = sqlc.arg(guild_id)::uuid AND p.status <> 'CLOSED'
ORDER BY p.id;

-- name: CancelGuildPartyApplications :many
WITH cancelled AS (
    UPDATE party.party_applications AS a
    SET status = 'CANCELLED', cancel_reason = 'GUILD_LEFT',
        decided_at = GREATEST(sqlc.arg(now)::timestamptz, a.created_at)
    FROM identity.character_profiles_v AS c
    WHERE a.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND a.status = 'PENDING'
      AND c.id = a.character_id AND c.account_id = sqlc.arg(account_id)
    RETURNING a.id, a.party_id
)
SELECT id, party_id FROM cancelled ORDER BY party_id, id;

-- name: DeleteAccountPartyGrants :exec
DELETE FROM party.party_password_grants
WHERE party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND account_id = sqlc.arg(account_id);
