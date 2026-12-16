-- 用途：會員合併前檢查雙方的隊伍資格，並鎖定需要重驗或撤銷授權的隊伍。

-- name: ListAccountMergeBlockers :many
WITH accounts AS (
    SELECT sqlc.arg(source_id)::uuid AS account_id
    UNION ALL
    SELECT sqlc.arg(target_id)::uuid AS account_id
)
SELECT a.account_id,
       EXISTS (
           SELECT 1
           FROM party.party_members AS m
           JOIN identity.character_profiles_v AS c ON c.id = m.character_id
           JOIN party.parties AS p ON p.id = m.party_id
           WHERE c.account_id = a.account_id AND m.left_at IS NULL
             AND (m.exclusive OR p.status IN ('RECRUITING', 'ACTIVE'))
       ) AS is_member,
       EXISTS (
           SELECT 1
           FROM party.party_applications AS app
           JOIN identity.character_profiles_v AS c ON c.id = app.character_id
           WHERE c.account_id = a.account_id AND app.status = 'PENDING'
       ) AS has_pending
FROM accounts AS a
ORDER BY a.account_id;

-- name: LockAccountMergeParties :many
-- 隱藏中的預約隊伍可能重新開放招募，雙方仍在隊的席位都要重驗。只有來源需要清除個人授權。
SELECT p.id
FROM party.parties AS p
WHERE p.id IN (
    SELECT m.party_id
    FROM party.party_members AS m
    JOIN identity.character_profiles_v AS c ON c.id = m.character_id
    WHERE m.left_at IS NULL AND c.account_id IN (sqlc.arg(source_id)::uuid, sqlc.arg(target_id)::uuid)
    UNION ALL
    SELECT v.party_id
    FROM party.party_visitors AS v
    JOIN identity.character_profiles_v AS c ON c.id = v.character_id
    WHERE c.account_id = sqlc.arg(source_id)
    UNION ALL
    SELECT g.party_id FROM party.party_password_grants AS g WHERE g.account_id = sqlc.arg(source_id)
)
ORDER BY p.id
FOR UPDATE OF p;
