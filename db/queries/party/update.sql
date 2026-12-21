-- 用途：修改隊伍設定與預約改即時時，重驗成員、鎖定受影響的隊伍並清除舊檢視授權。
-- name: ListPartyCharacterIDs :many
SELECT character_id::uuid AS id
FROM party.party_members
WHERE party_id = sqlc.arg(party_id) AND left_at IS NULL AND character_id IS NOT NULL
ORDER BY character_id;

-- name: ListStartActors :many
-- 預約改即時時，成員須取得活動資格，已有其他即時隊伍的待審者則須取消申請。
SELECT c.id AS character_id, c.account_id, true AS is_member
FROM party.party_members AS m
JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL
UNION ALL
SELECT c.id, c.account_id, false
FROM party.party_applications AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
WHERE a.party_id = sqlc.arg(party_id) AND a.status = 'PENDING'
ORDER BY character_id, is_member;

-- name: MakePartyMembersExclusive :exec
UPDATE party.party_members SET exclusive = true
WHERE party_id = sqlc.arg(party_id) AND left_at IS NULL AND character_id IS NOT NULL;

-- name: UpdatePartySettings :exec
UPDATE party.parties
SET timing = sqlc.arg(timing), scheduled_at = sqlc.narg(scheduled_at),
    active_until = sqlc.arg(active_until), type = sqlc.arg(type),
    target_raid_id = sqlc.narg(target_raid_id), target_map_id = sqlc.narg(target_map_id),
    target_custom_name = sqlc.narg(target_custom_name), title = sqlc.arg(title),
    note = sqlc.arg(note), channel = sqlc.narg(channel), requires_password = sqlc.arg(requires_password),
    password_ciphertext = sqlc.narg(password_ciphertext), requires_approval = sqlc.arg(requires_approval),
    allow_unlinked = sqlc.arg(allow_unlinked)
WHERE id = sqlc.arg(id);

-- name: DeletePartyPasswordGrants :exec
DELETE FROM party.party_password_grants WHERE party_id = sqlc.arg(party_id);

-- name: CancelApplicationsForSettings :many
UPDATE party.party_applications
SET status = 'CANCELLED', cancel_reason = 'SETTINGS_CHANGED', decided_at = sqlc.arg(decided_at)
WHERE party_id = sqlc.arg(party_id) AND status = 'PENDING' AND id = ANY(sqlc.arg(ids)::uuid[])
RETURNING id;

-- name: DeletePasswordGrantsForParties :exec
DELETE FROM party.party_password_grants WHERE party_id = ANY(sqlc.arg(party_ids)::uuid[]);
