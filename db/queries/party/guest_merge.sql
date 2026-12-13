-- 用途：登入既有會員時，保留參與紀錄並處理即時隊伍的跨隊衝突。帳號與角色均已上鎖。

-- name: ListGuestMembershipParties :many
-- 等待隊伍鎖時成員可能離隊，預查時把尚在隊的席位也列入。
SELECT DISTINCT party_id
FROM party.party_members
WHERE character_id = sqlc.arg(guest_character_id)::uuid;

-- name: MoveGuestPartyHistory :exec
UPDATE party.party_members
SET character_id = sqlc.arg(target_character_id)::uuid
WHERE party_id = ANY(sqlc.arg(party_ids)::uuid[])
  AND character_id = sqlc.arg(guest_character_id)::uuid AND left_at IS NOT NULL;

-- name: ShareAdoptedChatStart :exec
-- 收養後同隊的角色共用最早的訊息起點，先加入的角色離隊後也能延續。
WITH owned AS (
    SELECT id FROM identity.character_profiles_v WHERE account_id = sqlc.arg(target_account_id)
), starts AS (
    SELECT m.party_id, min(m.chat_after_id) AS after_id
    FROM party.party_members AS m JOIN owned AS c ON c.id = m.character_id
    WHERE m.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND m.left_at IS NULL
    GROUP BY m.party_id
    HAVING bool_or(m.character_id = sqlc.arg(guest_character_id)::uuid)
)
UPDATE party.party_members AS m
SET chat_after_id = s.after_id
FROM starts AS s
WHERE m.party_id = s.party_id AND m.character_id IN (SELECT id FROM owned)
  AND m.left_at IS NULL AND m.chat_after_id > s.after_id;

-- name: ListMergeActivities :many
-- 收養後訪客角色已屬於會員，仍要依角色 ID 區分原來的兩邊。
SELECT m.party_id, c.id AS character_id
FROM identity.character_profiles_v AS c
JOIN party.party_members AS m ON m.character_id = c.id
WHERE c.account_id = ANY(sqlc.arg(account_ids)::uuid[]) AND m.exclusive AND m.left_at IS NULL
ORDER BY m.party_id, c.id;

-- name: CancelGuestApplicationsForMerge :many
-- 同時結束待審並轉到會員角色，避免訪客帳號刪除時連帶刪掉通知所指的申請。
UPDATE party.party_applications
SET status = 'CANCELLED', cancel_reason = 'ACCEPTED_ELSEWHERE', decided_at = sqlc.arg(decided_at),
    character_id = sqlc.arg(target_character_id)::uuid
WHERE party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND character_id = sqlc.arg(guest_character_id)::uuid
  AND status = 'PENDING'
RETURNING id, party_id;

-- name: EndGuestConflict :one
-- 訪客帳號會被刪除，讓已離隊的紀錄跟著會員角色保留。
UPDATE party.party_members AS m
SET left_at = sqlc.arg(left_at), leave_reason = 'MERGE_CONFLICT', quick_password_verified = false,
    character_id = sqlc.arg(target_character_id)::uuid, left_revision = p.revision + 1,
    member_count_at_leave = (
        SELECT count(*)::smallint FROM party.party_members AS occupied
        WHERE occupied.party_id = sqlc.arg(party_id) AND occupied.left_at IS NULL
    )
FROM party.parties AS p
WHERE p.id = m.party_id AND m.party_id = sqlc.arg(party_id)
  AND m.character_id = sqlc.arg(guest_character_id)::uuid AND m.left_at IS NULL
RETURNING m.role;

-- name: PromoteFirstMember :execrows
UPDATE party.party_members AS candidate
SET role = 'LEADER'
WHERE candidate.party_id = sqlc.arg(party_id) AND candidate.id = (
    SELECT m.id FROM party.party_members AS m
    JOIN party.party_slots AS s ON s.id = m.slot_id AND s.party_id = m.party_id
    WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL AND m.character_id IS NOT NULL
    ORDER BY s.slot_order LIMIT 1
);

-- name: CloseEmptyParty :one
-- 原隊長已離開且沒有玩家可接任，剩餘的手動佔位一併結束。
WITH ended AS (
    UPDATE party.party_members AS m
    SET left_at = sqlc.arg(now)::timestamptz, leave_reason = 'PARTY_CLOSED'
    WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL AND m.character_id IS NULL
)
UPDATE party.parties AS p
SET status = 'CLOSED', close_reason = 'EMPTY', closed_at = sqlc.arg(now), updated_at = sqlc.arg(now),
    revision = revision + 1, hidden_reason = NULL, idle_stage = NULL
WHERE p.id = sqlc.arg(party_id) AND p.status <> 'CLOSED'
RETURNING p.revision;

-- name: CancelPendingForClosure :many
WITH cancelled AS (
    UPDATE party.party_applications AS app
    SET status = 'CANCELLED', cancel_reason = 'PARTY_CLOSED', decided_at = sqlc.arg(decided_at)
    WHERE app.party_id = sqlc.arg(party_id) AND app.status = 'PENDING'
    RETURNING app.id, app.character_id
)
SELECT a.id, c.account_id FROM cancelled AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
ORDER BY a.id;
