-- 用途：看房者在進房、申請、入隊、離隊、離房及變更密碼時調整看房資格與隊聊起點。

-- name: RecordPartyVisits :exec
-- 進房重送保留原進房時間，重新驗證成功才更新。grant_chat 為真時才設定隊聊起點（排除已送出的所有訊息），
-- 已有起點的重送不重算。
INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at, chat_after_id)
SELECT sqlc.arg(party_id), unnest(sqlc.arg(character_ids)::uuid[]), sqlc.arg(password_verified), sqlc.arg(entered_at),
       CASE WHEN sqlc.arg(grant_chat)::boolean THEN COALESCE((
           SELECT a.message_id FROM messaging.party_chat_activity_v AS a
           WHERE a.party_id = sqlc.arg(party_id) ORDER BY a.message_id DESC LIMIT 1
       ), 0)::bigint END
ON CONFLICT (party_id, character_id) DO UPDATE
SET password_verified = party.party_visitors.password_verified OR EXCLUDED.password_verified,
    entered_at = CASE WHEN EXCLUDED.password_verified AND NOT party.party_visitors.password_verified
                      THEN EXCLUDED.entered_at ELSE party.party_visitors.entered_at END,
    chat_after_id = COALESCE(party.party_visitors.chat_after_id, EXCLUDED.chat_after_id);

-- name: LockPartyChatVisitors :exec
-- 先等持有看房者共享鎖的發言提交，再由下一道語句讀取聊天起點。
SELECT character_id FROM party.party_visitors
WHERE party_id = sqlc.arg(party_id) AND chat_after_id IS NOT NULL
ORDER BY character_id FOR UPDATE;

-- name: GetVisitChatAfter :one
-- 同帳號看房者最早的聊天起點；沒有聊天資格時查無資料。
SELECT v.chat_after_id::bigint AS chat_after_id
FROM party.party_visitors AS v JOIN identity.character_profiles_v AS c ON c.id = v.character_id
WHERE v.party_id = sqlc.arg(party_id) AND c.account_id = sqlc.arg(account_id) AND v.chat_after_id IS NOT NULL
ORDER BY v.chat_after_id LIMIT 1;

-- name: LockPartyVisitorChatSender :one
-- 只鎖發言者仍有聊天資格的看房紀錄。移除資格的交易會等到訊息提交才繼續。
SELECT p.kind, p.scope, p.timing, p.status, p.requires_password, p.requires_approval, v.password_verified
FROM party.party_visitors AS v JOIN party.parties AS p ON p.id = v.party_id
WHERE v.party_id = sqlc.arg(party_id) AND v.character_id = sqlc.arg(character_id) AND v.chat_after_id IS NOT NULL
FOR SHARE OF v;

-- name: ListVisitorChatOnlyAccounts :many
-- 同帳號仍有成員時隊聊改依成員資格，其他有聊天資格的看房者每個帳號只需撤銷一次。
SELECT DISTINCT c.account_id
FROM party.party_visitors AS v JOIN identity.character_profiles_v AS c ON c.id = v.character_id
WHERE v.party_id = sqlc.arg(party_id) AND v.chat_after_id IS NOT NULL AND NOT EXISTS (
    SELECT 1 FROM party.party_members AS m
    JOIN identity.character_profiles_v AS a ON a.id = m.character_id
    WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL AND a.account_id = c.account_id
)
ORDER BY c.account_id;

-- name: ClearVisitorChat :exec
UPDATE party.party_visitors SET chat_after_id = NULL
WHERE party_id = sqlc.arg(party_id) AND chat_after_id IS NOT NULL;

-- name: ClearAccountVisitorChat :exec
UPDATE party.party_visitors AS v SET chat_after_id = NULL
FROM identity.character_profiles_v AS c
WHERE v.party_id = sqlc.arg(party_id) AND c.id = v.character_id
  AND c.account_id = sqlc.arg(account_id) AND v.chat_after_id IS NOT NULL;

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
-- 同帳號仍有成員時能繼續訂閱隊伍狀態，其他看房者每個帳號只需撤銷一次；has_chat 表示同時要撤銷隊聊訂閱。
SELECT c.account_id, bool_or(v.chat_after_id IS NOT NULL)::boolean AS has_chat
FROM party.party_visitors AS v JOIN identity.character_profiles_v AS c ON c.id = v.character_id
WHERE v.party_id = sqlc.arg(party_id) AND NOT EXISTS (
    SELECT 1 FROM party.party_members AS m
    JOIN identity.character_profiles_v AS a ON a.id = m.character_id
    WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL AND a.account_id = c.account_id
)
GROUP BY c.account_id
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

-- name: ListVisitorOnlyAccountsForParties :many
-- 同 ListVisitorOnlyAccounts，一次列出多隊；結果依隊伍與帳號排序。
SELECT v.party_id, c.account_id, bool_or(v.chat_after_id IS NOT NULL)::boolean AS has_chat
FROM party.party_visitors AS v JOIN identity.character_profiles_v AS c ON c.id = v.character_id
WHERE v.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND NOT EXISTS (
    SELECT 1 FROM party.party_members AS m
    JOIN identity.character_profiles_v AS a ON a.id = m.character_id
    WHERE m.party_id = v.party_id AND m.left_at IS NULL AND a.account_id = c.account_id
)
GROUP BY v.party_id, c.account_id
ORDER BY v.party_id, c.account_id;

-- name: DeleteVisitsForParties :exec
DELETE FROM party.party_visitors WHERE party_id = ANY(sqlc.arg(party_ids)::uuid[]);
