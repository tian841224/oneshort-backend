-- 用途：鎖定隊伍後確認每位成員的帳號，離隊與踢人只結束仍在隊上的成員資格。
-- name: ListMembersForDeparture :many
SELECT m.id, m.role, m.character_id, c.account_id
FROM party.party_members AS m
LEFT JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL
ORDER BY m.id;

-- name: EndPartyMemberships :execrows
-- 整批移出共用同一個更新前的佔位總數，包含手動佔位。
-- 只有結束訪客身分與離開公會時能移出隊長，主機時鐘誤差不得使離隊時間早於入隊。
UPDATE party.party_members AS m
SET left_at = GREATEST(sqlc.narg(left_at)::timestamptz, m.joined_at),
    leave_reason = sqlc.narg(leave_reason)::text, quick_password_verified = false,
    left_revision = CASE WHEN m.character_id IS NOT NULL THEN p.revision + 1 END,
    member_count_at_leave = CASE WHEN m.character_id IS NOT NULL THEN (
        SELECT count(*)::smallint FROM party.party_members AS occupied
        WHERE occupied.party_id = sqlc.arg(party_id) AND occupied.left_at IS NULL
    ) END
FROM party.parties AS p
WHERE p.id = m.party_id AND m.party_id = sqlc.arg(party_id) AND m.id = ANY(sqlc.arg(member_ids)::uuid[])
  AND m.left_at IS NULL
  AND CASE WHEN sqlc.narg(leave_reason)::text = 'GUEST_EXPIRED' THEN EXISTS (
      SELECT 1 FROM identity.character_profiles_v AS c
      WHERE c.id = m.character_id AND c.account_kind = 'GUEST'
  ) WHEN sqlc.narg(leave_reason)::text = 'GUILD_LEFT' THEN p.scope = 'GUILD' AND m.character_id IS NOT NULL
    ELSE m.role = 'MEMBER' END;
