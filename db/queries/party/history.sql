-- 用途：同帳號所有角色各隊只列一筆，保留首次加入時間與曾任隊長的身分。

-- name: ListPartyHistory :many
-- 先彙整所有參與期間，再依最後一次離隊時間判斷是否仍在保留期限內。
WITH participation AS (
    SELECT DISTINCT ON (m.party_id)
        m.party_id, m.left_at, m.member_count_at_leave,
        (min(m.joined_at) OVER same_party)::timestamptz AS joined_at,
        CASE WHEN bool_or(m.role = 'LEADER') OVER same_party THEN 'LEADER' ELSE 'MEMBER' END::text AS role
    FROM identity.character_profiles_v AS c
    JOIN party.party_members AS m ON m.character_id = c.id
    WHERE c.account_id = sqlc.arg(account_id)
    WINDOW same_party AS (PARTITION BY m.party_id)
    -- 各執行個體的時鐘可能有誤差，離隊先後以隊伍版本為準，舊紀錄才比較離隊時間。
    ORDER BY m.party_id, (m.left_at IS NULL) DESC, m.left_revision DESC NULLS LAST, m.left_at DESC
), recent AS (
    SELECT * FROM participation AS a
    WHERE a.left_at IS NULL OR a.left_at > sqlc.arg(cutoff)::timestamptz
), entries AS (
    SELECT * FROM recent AS r
    WHERE sqlc.narg(after_joined_at)::timestamptz IS NULL
       OR (r.joined_at, r.party_id) < (sqlc.narg(after_joined_at)::timestamptz, sqlc.narg(after_party_id)::uuid)
    ORDER BY r.joined_at DESC, r.party_id DESC
    LIMIT sqlc.arg(page_limit)::integer
)
-- 游標後已無資料時仍須回傳總數。沒有快照的離隊紀錄依成員在隊的時間區間回推。
SELECT totals.total, p.id AS party_id, p.title, p.kind, p.type, e.joined_at, e.role,
       COALESCE(e.member_count_at_leave, (
           SELECT count(*) FROM party.party_members AS member
           WHERE member.party_id = e.party_id AND (
               (e.left_at IS NULL AND member.left_at IS NULL)
               OR (member.joined_at <= e.left_at AND (member.left_at IS NULL OR member.left_at >= e.left_at))
           )
       ))::integer AS member_count
FROM (SELECT count(*) AS total FROM recent) AS totals
LEFT JOIN entries AS e ON true
LEFT JOIN party.parties AS p ON p.id = e.party_id
ORDER BY e.joined_at DESC, e.party_id DESC;
