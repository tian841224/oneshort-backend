-- 用途：訪客結束身分時，依帳號找出受影響隊伍，上鎖後再處理申請、交接與個人看房資格。

-- name: ListGuestParties :many
SELECT DISTINCT party_id
FROM party.guest_activity_v
WHERE account_id = sqlc.arg(account_id)
ORDER BY party_id;

-- name: ListDepartureRosters :many
-- 等待隊伍鎖時原成員可能已被移出，只取仍在隊的最新名單。
SELECT m.party_id, m.id, m.role, m.character_id, c.account_id
FROM party.party_members AS m
JOIN party.party_slots AS s ON s.party_id = m.party_id AND s.id = m.slot_id
LEFT JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND m.left_at IS NULL
  AND EXISTS (
      SELECT 1 FROM party.party_members AS departing
      JOIN identity.character_profiles_v AS owner ON owner.id = departing.character_id
      WHERE departing.party_id = m.party_id AND departing.left_at IS NULL
        AND owner.account_id = sqlc.arg(account_id) AND owner.account_kind = sqlc.arg(account_kind)
  )
ORDER BY m.party_id, s.slot_order;

-- name: PromotePartySuccessor :execrows
UPDATE party.party_members
SET role = 'LEADER'
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(member_id)
  AND left_at IS NULL AND role = 'MEMBER' AND character_id IS NOT NULL;

-- name: CancelGuestApplications :execrows
UPDATE party.party_applications AS a
SET status = 'CANCELLED', cancel_reason = 'GUEST_EXPIRED',
    decided_at = GREATEST(sqlc.arg(now)::timestamptz, a.created_at)
FROM identity.character_profiles_v AS c
WHERE a.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND a.status = 'PENDING'
  AND c.id = a.character_id AND c.account_id = sqlc.arg(account_id) AND c.account_kind = 'GUEST';

-- name: DeleteVisitsByAccountKind :many
WITH removed AS (
    DELETE FROM party.party_visitors AS v
    USING identity.character_profiles_v AS c
    WHERE v.party_id = ANY(sqlc.arg(party_ids)::uuid[])
      AND c.id = v.character_id AND c.account_id = sqlc.arg(account_id) AND c.account_kind = sqlc.arg(account_kind)
    RETURNING v.party_id, v.chat_after_id IS NOT NULL AS had_chat
)
SELECT party_id, bool_or(had_chat)::boolean AS had_chat FROM removed GROUP BY party_id ORDER BY party_id;

-- name: DeleteGuestPasswordGrants :exec
DELETE FROM party.party_password_grants AS g
WHERE g.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND g.account_id = sqlc.arg(account_id)
  AND EXISTS (
      SELECT 1 FROM identity.character_profiles_v AS c
      WHERE c.account_id = g.account_id AND c.account_kind = 'GUEST'
  );
