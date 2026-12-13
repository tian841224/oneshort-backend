-- 用途：快速隊伍在進房、申請、入隊、離隊及變更密碼時調整看房資格。

-- name: RecordPartyVisits :exec
-- 進房重送保留原進房時間，重新驗證成功才更新。
INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at)
SELECT sqlc.arg(party_id), unnest(sqlc.arg(character_ids)::uuid[]), sqlc.arg(password_verified), sqlc.arg(entered_at)
ON CONFLICT (party_id, character_id) DO UPDATE
SET password_verified = EXCLUDED.password_verified, entered_at = EXCLUDED.entered_at
WHERE EXCLUDED.password_verified AND NOT party.party_visitors.password_verified;

-- name: DeletePartyVisit :exec
DELETE FROM party.party_visitors
WHERE party_id = sqlc.arg(party_id) AND character_id = sqlc.arg(character_id);

-- name: DeleteAccountVisits :exec
DELETE FROM party.party_visitors AS v
USING identity.character_profiles_v AS c
WHERE v.party_id = sqlc.arg(party_id) AND c.id = v.character_id AND c.account_id = sqlc.arg(account_id);

-- name: ClearQuickMemberPasswords :exec
UPDATE party.party_members SET quick_password_verified = false
WHERE party_id = sqlc.arg(party_id) AND left_at IS NULL AND quick_password_verified;

-- name: ClearVisitorPasswords :exec
UPDATE party.party_visitors SET password_verified = false
WHERE party_id = sqlc.arg(party_id) AND password_verified;

-- name: ListVisitorOnlyAccounts :many
-- 同帳號仍有成員時能繼續訂閱隊伍狀態，其他看房者每個帳號只需撤銷一次。
SELECT DISTINCT c.account_id
FROM party.party_visitors AS v JOIN identity.character_profiles_v AS c ON c.id = v.character_id
WHERE v.party_id = sqlc.arg(party_id) AND NOT EXISTS (
    SELECT 1 FROM party.party_members AS m
    JOIN identity.character_profiles_v AS a ON a.id = m.character_id
    WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL AND a.account_id = c.account_id
)
ORDER BY c.account_id;

-- name: DeletePartyVisits :exec
DELETE FROM party.party_visitors WHERE party_id = sqlc.arg(party_id);

-- name: ListAccountPartyCharacters :many
-- 自行離隊可能新增看房紀錄，須在鎖隊伍前依序鎖住這些角色。
SELECT c.id FROM party.party_members AS m
JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = sqlc.arg(party_id) AND c.account_id = sqlc.arg(account_id)
  AND m.left_at IS NULL AND m.role = 'MEMBER'
ORDER BY c.id;
