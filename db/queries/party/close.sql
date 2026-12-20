-- 用途：關團時結束所有在隊席位與待審申請，保留關閉時的成員名單。

-- name: CloseParties :many
-- 一次關閉多隊。多台主機的時鐘可能有誤差，每隊的席位和待審申請共用不早於各筆建立時間的關團時間；
-- 無人接任時，離會者已結束在隊資格，仍需納入該隊關團時間下界。
WITH closing AS (
    SELECT t.party_id, GREATEST(sqlc.arg(now)::timestamptz, max(m.joined_at), max(m.left_at), (
        SELECT max(app.created_at) FROM party.party_applications AS app
        WHERE app.party_id = t.party_id AND app.status = 'PENDING'
    )) AS closed_at
    FROM unnest(sqlc.arg(party_ids)::uuid[]) AS t(party_id)
    LEFT JOIN party.party_members AS m ON m.party_id = t.party_id
        AND (m.left_at IS NULL OR (sqlc.arg(reason)::text = 'EMPTY' AND m.leave_reason = 'GUILD_LEFT'))
    GROUP BY t.party_id
)
UPDATE party.parties AS p
SET status = 'CLOSED', close_reason = sqlc.arg(reason)::text,
    closed_at = closing.closed_at, updated_at = closing.closed_at,
    revision = revision + 1, hidden_reason = NULL, idle_stage = NULL
FROM closing
WHERE p.id = closing.party_id AND p.status <> 'CLOSED'
RETURNING p.id, p.revision;

-- name: EndMembershipsForClosures :many
-- 一次結束多隊的成員，手動佔位保留在原席位並計入離隊前人數；每隊每個帳號只回傳一筆，隊長帳號一律取隊長角色。
WITH ended AS (
    UPDATE party.party_members AS m
    SET left_at = p.closed_at, leave_reason = 'PARTY_CLOSED', quick_password_verified = false,
        left_revision = CASE WHEN m.character_id IS NOT NULL THEN p.revision END,
        member_count_at_leave = CASE WHEN m.character_id IS NOT NULL THEN (
            SELECT count(*)::smallint FROM party.party_members AS occupied
            WHERE occupied.party_id = m.party_id AND occupied.left_at IS NULL
        ) END
    FROM party.parties AS p
    WHERE p.id = m.party_id AND p.status = 'CLOSED'
      AND m.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND m.left_at IS NULL
    RETURNING m.party_id, m.character_id, m.role
)
SELECT DISTINCT ON (e.party_id, c.account_id) e.party_id, c.account_id, c.id AS character_id, e.role
FROM ended AS e JOIN identity.character_profiles_v AS c ON c.id = e.character_id
ORDER BY e.party_id, c.account_id, (e.role = 'LEADER') DESC, c.id;

-- name: CancelPendingForClosures :many
WITH cancelled AS (
    UPDATE party.party_applications AS app
    SET status = 'CANCELLED', cancel_reason = 'PARTY_CLOSED', decided_at = p.closed_at
    FROM party.parties AS p
    WHERE p.id = app.party_id AND p.status = 'CLOSED'
      AND app.party_id = ANY(sqlc.arg(party_ids)::uuid[]) AND app.status = 'PENDING'
    RETURNING app.id, app.party_id, app.character_id
)
SELECT a.id, a.party_id, c.account_id FROM cancelled AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
ORDER BY a.party_id, a.id;
