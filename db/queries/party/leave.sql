-- 用途：鎖定隊伍後確認每位成員的帳號，離隊與踢人只結束仍在隊上的成員資格。
-- name: ListMembersForDeparture :many
SELECT m.id, m.role, m.character_id, c.account_id
FROM party.party_members AS m
LEFT JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL
ORDER BY m.id;

-- name: EndPartyMemberships :execrows
-- 整批移出共用同一個更新前的佔位總數，包含手動佔位。
UPDATE party.party_members AS m
SET left_at = sqlc.arg(left_at), leave_reason = sqlc.arg(leave_reason), quick_password_verified = false,
    left_revision = CASE WHEN m.character_id IS NOT NULL THEN p.revision + 1 END,
    member_count_at_leave = CASE WHEN m.character_id IS NOT NULL THEN (
        SELECT count(*)::smallint FROM party.party_members AS occupied
        WHERE occupied.party_id = sqlc.arg(party_id) AND occupied.left_at IS NULL
    ) END
FROM party.parties AS p
WHERE p.id = m.party_id AND m.party_id = sqlc.arg(party_id) AND m.id = ANY(sqlc.arg(member_ids)::uuid[])
  AND m.role = 'MEMBER' AND m.left_at IS NULL;
