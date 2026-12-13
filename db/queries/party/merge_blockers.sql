-- 用途：會員合併前檢查雙方帳號所有角色，含停用角色。隱藏中的即時隊伍仍佔用活動資格。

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
