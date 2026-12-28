-- 用途：同帳號所有角色各隊只列一筆，保留首次加入時間與曾任隊長的身分。

-- name: ListPartyHistory :many
-- 先彙整所有參與期間，再依最後一次離隊時間判斷是否仍在保留期限內。
WITH participation AS (
    SELECT DISTINCT ON (m.party_id)
        m.party_id, m.left_at, m.leave_reason, m.member_count_at_leave, c.account_kind,
        (min(m.joined_at) OVER same_party)::timestamptz AS joined_at,
        CASE WHEN bool_or(m.role = 'LEADER') OVER same_party THEN 'LEADER' ELSE 'MEMBER' END::text AS role,
        CASE WHEN m.left_at IS NULL THEN 'JOINED' WHEN m.leave_reason = 'PARTY_CLOSED' THEN 'CLOSED' ELSE 'LEFT' END::text AS status
    FROM identity.character_profiles_v AS c
    JOIN party.member_periods_v AS m ON m.character_id = c.id
    WHERE c.account_id = sqlc.arg(account_id)
    WINDOW same_party AS (PARTITION BY m.party_id)
    -- 仍在隊或留到關團的角色優先。其餘離隊先後以隊伍版本為準，舊紀錄才比較離隊時間。
    ORDER BY m.party_id, CASE WHEN m.left_at IS NULL THEN 0 WHEN m.leave_reason = 'PARTY_CLOSED' THEN 1 ELSE 2 END,
             m.left_revision DESC NULLS LAST, m.left_at DESC
), recent AS (
    SELECT a.* FROM participation AS a
    JOIN party.parties AS p ON p.id = a.party_id
    LEFT JOIN guild.active_members_v AS gm ON gm.guild_id = p.guild_id AND gm.account_id = sqlc.arg(account_id)
    WHERE (a.left_at IS NULL OR a.left_at > sqlc.arg(cutoff)::timestamptz)
      AND (p.scope = 'PUBLIC' OR (a.account_kind = 'MEMBER' AND gm.account_id IS NOT NULL))
), entries AS (
    SELECT * FROM recent AS r
    WHERE sqlc.narg(after_joined_at)::timestamptz IS NULL
       OR (r.joined_at, r.party_id) < (sqlc.narg(after_joined_at)::timestamptz, sqlc.narg(after_party_id)::uuid)
    ORDER BY r.joined_at DESC, r.party_id DESC
    LIMIT sqlc.arg(page_limit)::integer
)
-- 游標後已無資料時仍須回傳總數。無快照時依同一份參與期間計數。
-- 已加入且留到關團的席位必然晚於一般離隊者離開，不比較兩台主機的離隊時間。
SELECT totals.total, p.id AS party_id, p.title, p.kind, p.type, e.joined_at, e.role, e.status,
       COALESCE(e.member_count_at_leave, (
           SELECT count(*) FROM party.member_periods_v AS member
           WHERE member.party_id = e.party_id AND CASE
               WHEN e.left_at IS NULL THEN member.left_at IS NULL
               WHEN e.leave_reason = 'PARTY_CLOSED' THEN member.leave_reason = 'PARTY_CLOSED'
               ELSE member.joined_at <= e.left_at AND (
                   member.left_at IS NULL OR member.leave_reason = 'PARTY_CLOSED' OR member.left_at >= e.left_at
               )
           END
       ))::integer AS member_count
FROM (SELECT count(*) AS total FROM recent) AS totals
LEFT JOIN entries AS e ON true
LEFT JOIN party.parties AS p ON p.id = e.party_id
ORDER BY e.joined_at DESC, e.party_id DESC;
