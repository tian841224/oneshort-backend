-- 用途：鎖定隊伍後確認每位成員的帳號，離隊與踢人只結束仍在隊上的成員資格。
-- name: ListMembersForDeparture :many
SELECT m.id, m.role, m.character_id, c.account_id
FROM party.party_members AS m
LEFT JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL
ORDER BY m.id;

-- name: EndPartyMemberships :execrows
UPDATE party.party_members
SET left_at = sqlc.arg(left_at), leave_reason = sqlc.arg(leave_reason), quick_password_verified = false
WHERE party_id = sqlc.arg(party_id) AND id = ANY(sqlc.arg(member_ids)::uuid[])
  AND role = 'MEMBER' AND left_at IS NULL;
