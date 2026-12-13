-- 用途：party 的讀取查詢：隊伍詳情、席位與佔用者、檢視者與隊伍的關係，以及列表。
-- 角色顯示資料一律讀時 JOIN identity.character_profiles_v，目標名稱 JOIN catalog 的公開 view，不複製進隊伍表。

-- name: GetParty :one
SELECT
    p.id, p.kind, p.scope, p.guild_id, p.timing, p.scheduled_at, p.type,
    p.target_raid_id, p.target_map_id, p.target_custom_name,
    COALESCE(rt.name, mp.name, p.target_custom_name)::text AS target_name,
    p.title, p.note, p.channel,
    p.requires_password, p.password_ciphertext, p.requires_approval, p.allow_unlinked, p.show_channel_on_card,
    p.status, p.hidden_reason, p.active_until, p.close_reason, p.closed_at,
    p.revision, p.created_at, p.updated_at
FROM party.parties AS p
LEFT JOIN catalog.raid_targets_v AS rt ON rt.id = p.target_raid_id
LEFT JOIN catalog.maps_v AS mp ON mp.id = p.target_map_id
WHERE p.id = sqlc.arg(id);

-- name: ListPartySlots :many
-- 關團後依席位顯示關閉時的名單，包含手動佔位。先前離隊的紀錄可能仍指向同一格。
SELECT
    s.id, s.slot_order, s.job_class_ids, s.min_level, s.max_level, s.is_required, s.note,
    m.id AS member_id, m.role AS member_role, m.character_id, m.placeholder_label, m.joined_at,
    c.code AS character_code, c.name AS character_name, c.job_class_id AS character_job_class_id, c.level AS character_level
FROM party.party_slots AS s
JOIN party.parties AS p ON p.id = s.party_id
LEFT JOIN party.party_members AS m ON m.party_id = s.party_id AND m.slot_id = s.id
    AND CASE WHEN p.status = 'CLOSED' THEN m.leave_reason = 'PARTY_CLOSED' ELSE m.left_at IS NULL END
LEFT JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE s.party_id = sqlc.arg(party_id)
ORDER BY s.slot_order;

-- name: GetPartyAccess :one
-- 以單一快照讀取同帳號所有角色。限時檢視授權不影響進房、入隊或訂閱。
WITH owned AS (
    SELECT c.id FROM identity.character_profiles_v AS c WHERE c.account_id = sqlc.arg(account_id)
), members AS (
    SELECT m.role, m.left_at, m.leave_reason, m.quick_password_verified, m.chat_after_id
    FROM party.party_members AS m JOIN owned ON owned.id = m.character_id
    WHERE m.party_id = sqlc.arg(party_id) AND (m.left_at IS NULL OR m.leave_reason = 'PARTY_CLOSED')
), visits AS (
    SELECT v.password_verified FROM party.party_visitors AS v JOIN owned ON owned.id = v.character_id
    WHERE v.party_id = sqlc.arg(party_id)
)
SELECT p.kind, p.scope, p.timing, p.status, p.requires_password,
       EXISTS (SELECT 1 FROM members WHERE left_at IS NULL) AS is_member,
       COALESCE((SELECT min(chat_after_id) FROM members WHERE left_at IS NULL), 0)::bigint AS chat_after_id,
       EXISTS (SELECT 1 FROM members WHERE left_at IS NULL AND role = 'LEADER') AS is_leader,
       EXISTS (SELECT 1 FROM members WHERE leave_reason = 'PARTY_CLOSED') AS member_at_close,
       EXISTS (SELECT 1 FROM party.party_applications AS a JOIN owned ON owned.id = a.character_id
               WHERE a.party_id = p.id AND a.status = 'PENDING') AS pending,
       EXISTS (SELECT 1 FROM visits) AS visited,
       (EXISTS (SELECT 1 FROM visits WHERE password_verified)
          OR EXISTS (SELECT 1 FROM members WHERE left_at IS NULL AND quick_password_verified))::boolean AS quick_verified
FROM party.parties AS p WHERE p.id = sqlc.arg(party_id);

-- name: LockPartyChatSender :one
-- 只鎖發言者仍有效的成員紀錄。結束該席位的交易會等到訊息提交才繼續。
SELECT p.kind, p.scope, p.timing, p.status
FROM party.party_members AS m JOIN party.parties AS p ON p.id = m.party_id
WHERE m.party_id = sqlc.arg(party_id) AND m.character_id = sqlc.arg(character_id) AND m.left_at IS NULL
FOR SHARE OF m;

-- name: HasActivePasswordGrant :one
SELECT EXISTS (
    SELECT 1 FROM party.party_password_grants
    WHERE party_id = sqlc.arg(party_id) AND account_id = sqlc.arg(account_id) AND expires_at > sqlc.arg(now)
);

-- name: ListPublicParties :many
-- 公開列表：公開、招募中或已滿員的隊伍，條件固定，才能使用 parties_public_list_idx；
-- 與 ListMyParties 分成兩個查詢，避免 generic plan 因 OR 條件而無法使用部分索引。
-- 其餘條件都是可選篩選；職業與等級篩選要求「至少有一格空位符合」。排序與游標：(created_at, id) 降序。
SELECT
    p.id, p.kind, p.scope, p.timing, p.scheduled_at, p.type,
    COALESCE(rt.name, mp.name, p.target_custom_name)::text AS target_name,
    p.title, p.channel, p.requires_password, p.requires_approval, p.allow_unlinked, p.show_channel_on_card,
    p.status, p.active_until, p.revision, p.created_at,
    (SELECT count(*) FROM party.party_slots AS s WHERE s.party_id = p.id)::integer AS slot_count,
    (SELECT count(*) FROM party.party_members AS m WHERE m.party_id = p.id AND m.left_at IS NULL)::integer AS member_count,
    lc.id AS leader_id, lc.name AS leader_name, lc.job_class_id AS leader_job_class_id, lc.level AS leader_level
FROM party.parties AS p
LEFT JOIN catalog.raid_targets_v AS rt ON rt.id = p.target_raid_id
LEFT JOIN catalog.maps_v AS mp ON mp.id = p.target_map_id
LEFT JOIN LATERAL (
    SELECT lm.character_id
    FROM party.party_members AS lm
    WHERE lm.party_id = p.id AND lm.role = 'LEADER'
    ORDER BY (lm.left_at IS NULL) DESC, lm.joined_at DESC
    LIMIT 1
) AS leader ON true
LEFT JOIN identity.character_profiles_v AS lc ON lc.id = leader.character_id
WHERE p.scope = 'PUBLIC' AND p.status IN ('RECRUITING', 'ACTIVE')
  AND (sqlc.narg(status)::text IS NULL OR p.status = sqlc.narg(status)::text)
  AND (sqlc.narg(kind)::text IS NULL OR p.kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(type)::text IS NULL OR p.type = sqlc.narg(type)::text)
  AND (sqlc.narg(target_name)::text IS NULL OR COALESCE(rt.name, mp.name, p.target_custom_name) = sqlc.narg(target_name)::text)
  AND (
        NOT sqlc.arg(now_only)::boolean
        OR (
            p.status <> 'CLOSED'
            AND (p.timing = 'IMMEDIATE' OR (p.scheduled_at <= sqlc.arg(now) AND sqlc.arg(now) <= p.active_until))
        )
    )
  AND (
        (sqlc.narg(job_class_id)::smallint IS NULL AND sqlc.narg(level)::smallint IS NULL)
        OR EXISTS (
            SELECT 1
            FROM party.party_slots AS fs
            WHERE fs.party_id = p.id
              AND NOT EXISTS (SELECT 1 FROM party.party_members AS fm WHERE fm.slot_id = fs.id AND fm.left_at IS NULL)
              AND (sqlc.narg(job_class_id)::smallint IS NULL OR cardinality(fs.job_class_ids) = 0 OR sqlc.narg(job_class_id)::smallint = ANY (fs.job_class_ids))
              AND (sqlc.narg(level)::smallint IS NULL OR (
                    (fs.min_level IS NULL OR fs.min_level <= sqlc.narg(level)::smallint)
                    AND (fs.max_level IS NULL OR sqlc.narg(level)::smallint <= fs.max_level)
              ))
        )
    )
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL OR (p.created_at, p.id) < (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY p.created_at DESC, p.id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: ListMyParties :many
-- 同帳號多個角色只列一隊。人數、隊長和空位都以 leave_reason 比對名單，
-- NULL 代表仍在隊，PARTY_CLOSED 代表關閉時仍在隊。
SELECT
    p.id, p.kind, p.scope, p.timing, p.scheduled_at, p.type,
    COALESCE(rt.name, mp.name, p.target_custom_name)::text AS target_name,
    p.title, p.channel, p.requires_password, p.requires_approval, p.allow_unlinked, p.show_channel_on_card,
    p.status, p.active_until, p.revision, p.created_at,
    (SELECT count(*) FROM party.party_slots AS s WHERE s.party_id = p.id)::integer AS slot_count,
    (SELECT count(*) FROM party.party_members AS m
     WHERE m.party_id = p.id
       AND m.leave_reason IS NOT DISTINCT FROM mine.leave_reason
    )::integer AS member_count,
    lc.id AS leader_id, lc.name AS leader_name, lc.job_class_id AS leader_job_class_id, lc.level AS leader_level
FROM (
    SELECT DISTINCT mm.party_id, mm.leave_reason
    FROM party.party_members AS mm
    JOIN identity.character_profiles_v AS mc ON mc.id = mm.character_id
    WHERE mc.account_id = sqlc.arg(account_id) AND (mm.leave_reason IS NULL OR mm.leave_reason = 'PARTY_CLOSED')
) AS mine
JOIN party.parties AS p ON p.id = mine.party_id
LEFT JOIN catalog.raid_targets_v AS rt ON rt.id = p.target_raid_id
LEFT JOIN catalog.maps_v AS mp ON mp.id = p.target_map_id
LEFT JOIN party.party_members AS leader ON leader.party_id = p.id AND leader.role = 'LEADER'
    AND leader.leave_reason IS NOT DISTINCT FROM mine.leave_reason
LEFT JOIN identity.character_profiles_v AS lc ON lc.id = leader.character_id
WHERE (
        (p.status <> 'CLOSED' AND mine.leave_reason IS NULL)
        OR (p.status = 'CLOSED' AND mine.leave_reason = 'PARTY_CLOSED' AND p.closed_at > sqlc.arg(closed_since))
    )
  AND (sqlc.narg(status)::text IS NULL OR p.status = sqlc.narg(status)::text)
  AND (sqlc.narg(kind)::text IS NULL OR p.kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(type)::text IS NULL OR p.type = sqlc.narg(type)::text)
  AND (sqlc.narg(target_name)::text IS NULL OR COALESCE(rt.name, mp.name, p.target_custom_name) = sqlc.narg(target_name)::text)
  AND (
        NOT sqlc.arg(now_only)::boolean
        OR (
            p.status <> 'CLOSED'
            AND (p.timing = 'IMMEDIATE' OR (p.scheduled_at <= sqlc.arg(now) AND sqlc.arg(now) <= p.active_until))
        )
    )
  AND (
        (sqlc.narg(job_class_id)::smallint IS NULL AND sqlc.narg(level)::smallint IS NULL)
        OR EXISTS (
            SELECT 1
            FROM party.party_slots AS fs
            WHERE fs.party_id = p.id
              AND NOT EXISTS (
                  SELECT 1 FROM party.party_members AS fm
                  WHERE fm.party_id = fs.party_id AND fm.slot_id = fs.id
                    AND fm.leave_reason IS NOT DISTINCT FROM mine.leave_reason
              )
              AND (sqlc.narg(job_class_id)::smallint IS NULL OR cardinality(fs.job_class_ids) = 0 OR sqlc.narg(job_class_id)::smallint = ANY (fs.job_class_ids))
              AND (sqlc.narg(level)::smallint IS NULL OR (
                    (fs.min_level IS NULL OR fs.min_level <= sqlc.narg(level)::smallint)
                    AND (fs.max_level IS NULL OR sqlc.narg(level)::smallint <= fs.max_level)
              ))
        )
    )
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL OR (p.created_at, p.id) < (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY p.created_at DESC, p.id DESC
LIMIT sqlc.arg(page_limit)::integer;
