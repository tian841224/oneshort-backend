-- 用途：修改隊伍設定與預約改即時時，重驗成員、鎖定受影響的隊伍並清除舊檢視授權。
-- name: ListPartyCharacterIDs :many
SELECT character_id::uuid AS id
FROM party.party_members
WHERE party_id = sqlc.arg(party_id) AND left_at IS NULL AND character_id IS NOT NULL
ORDER BY character_id;

-- name: ListStartPartyIDs :many
SELECT sqlc.arg(party_id)::uuid AS id
UNION
SELECT a.party_id AS id
FROM party.party_applications a
JOIN party.parties p ON p.id = a.party_id
WHERE a.character_id = ANY(sqlc.arg(character_ids)::uuid[])
    AND a.status = 'PENDING' AND p.timing = 'IMMEDIATE'
ORDER BY id;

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
    allow_unlinked = sqlc.arg(allow_unlinked), show_channel_on_card = sqlc.arg(show_channel_on_card)
WHERE id = sqlc.arg(id);

-- name: DeletePartyPasswordGrants :exec
DELETE FROM party.party_password_grants WHERE party_id = sqlc.arg(party_id);

-- name: CancelApplicationsForSettings :many
UPDATE party.party_applications
SET status = 'CANCELLED', cancel_reason = 'SETTINGS_CHANGED', decided_at = sqlc.arg(decided_at)
WHERE party_id = sqlc.arg(party_id) AND status = 'PENDING' AND id = ANY(sqlc.arg(ids)::uuid[])
RETURNING id;
