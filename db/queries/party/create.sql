-- 用途：party 建立隊伍的寫入查詢：隊伍、席位與隊長成員在同一個交易內寫入。
-- 時間一律由程式以注入的 clock 傳入，資料表沒有預設值。

-- name: InsertParty :exec
INSERT INTO party.parties (
    id, kind, scope, guild_id, timing, scheduled_at, type,
    target_raid_id, target_map_id, target_custom_name,
    title, note, channel,
    requires_password, password_ciphertext, requires_approval, allow_unlinked, show_channel_on_card,
    status, hidden_reason, idle_stage, last_activity_at, active_until, close_reason, closed_at,
    revision, created_at, updated_at, generated_by_match_run_id
) VALUES (
    sqlc.arg(id), sqlc.arg(kind), sqlc.arg(scope), sqlc.narg(guild_id), sqlc.arg(timing), sqlc.narg(scheduled_at), sqlc.arg(type),
    sqlc.narg(target_raid_id), sqlc.narg(target_map_id), sqlc.narg(target_custom_name),
    sqlc.arg(title), sqlc.arg(note), sqlc.narg(channel),
    sqlc.arg(requires_password), sqlc.narg(password_ciphertext), sqlc.arg(requires_approval), sqlc.arg(allow_unlinked), false,
    sqlc.arg(status), NULL, NULL, sqlc.arg(last_activity_at), sqlc.arg(active_until), NULL, NULL,
    sqlc.arg(revision), sqlc.arg(created_at), sqlc.arg(created_at), sqlc.narg(generated_by_match_run_id)
);

-- name: InsertSlot :exec
INSERT INTO party.party_slots (id, party_id, slot_order, job_class_ids, min_level, max_level, is_required, is_open, note)
VALUES (
    sqlc.arg(id), sqlc.arg(party_id), sqlc.arg(slot_order), sqlc.arg(job_class_ids)::smallint[],
    sqlc.narg(min_level), sqlc.narg(max_level), sqlc.arg(is_required), sqlc.arg(is_open), sqlc.arg(note)
);

-- name: InsertLeaderMember :exec
INSERT INTO party.party_members (id, party_id, slot_id, character_id, role, exclusive, placeholder_label, joined_at, left_at, leave_reason)
VALUES (sqlc.arg(id), sqlc.arg(party_id), sqlc.arg(slot_id), sqlc.arg(character_id), 'LEADER', sqlc.arg(exclusive), NULL, sqlc.arg(joined_at), NULL, NULL);

-- name: InsertGuildMatchParties :exec
-- 公會配對一次寫入所有隊伍，陣列依名單順序一一對應。配對隊伍一律是公會預約首領隊：
-- 沒有密碼、地圖、自訂目標與頻道，目標是清單中的首領。
INSERT INTO party.parties (
    id, kind, scope, guild_id, timing, scheduled_at, type,
    target_raid_id, target_map_id, target_custom_name,
    title, note, channel,
    requires_password, password_ciphertext, requires_approval, allow_unlinked, show_channel_on_card,
    status, hidden_reason, idle_stage, last_activity_at, active_until, close_reason, closed_at,
    revision, created_at, updated_at, generated_by_match_run_id
)
SELECT
    t.id, t.kind, t.scope, sqlc.arg(guild_id)::uuid, t.timing, t.scheduled_at, t.type,
    t.target_raid_id, NULL, NULL,
    t.title, t.note, NULL,
    false, NULL, t.requires_approval, t.allow_unlinked, false,
    t.status, NULL, NULL, t.last_activity_at, t.active_until, NULL, NULL,
    t.revision, t.created_at, t.created_at, t.generated_by_match_run_id
FROM (SELECT
    unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(kinds)::text[]) AS kind,
    unnest(sqlc.arg(scopes)::text[]) AS scope, unnest(sqlc.arg(timings)::text[]) AS timing,
    unnest(sqlc.arg(scheduled_ats)::timestamptz[]) AS scheduled_at, unnest(sqlc.arg(types)::text[]) AS type,
    unnest(sqlc.arg(target_raid_ids)::uuid[]) AS target_raid_id, unnest(sqlc.arg(titles)::text[]) AS title,
    unnest(sqlc.arg(notes)::text[]) AS note, unnest(sqlc.arg(requires_approvals)::boolean[]) AS requires_approval,
    unnest(sqlc.arg(allow_unlinkeds)::boolean[]) AS allow_unlinked, unnest(sqlc.arg(statuses)::text[]) AS status,
    unnest(sqlc.arg(last_activity_ats)::timestamptz[]) AS last_activity_at,
    unnest(sqlc.arg(active_untils)::timestamptz[]) AS active_until, unnest(sqlc.arg(revisions)::bigint[]) AS revision,
    unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at, unnest(sqlc.arg(match_run_ids)::uuid[]) AS generated_by_match_run_id
) AS t;

-- name: InsertSlots :exec
-- 一次寫入多隊的席位。job_class_ids 以 '{1,2}' 文字傳入（各席位長度不同）；等級為 0 代表沒有限制。
INSERT INTO party.party_slots (id, party_id, slot_order, job_class_ids, min_level, max_level, is_required, is_open, note)
SELECT t.id, t.party_id, t.slot_order, t.job_class_ids::smallint[], NULLIF(t.min_level, 0), NULLIF(t.max_level, 0), t.is_required, t.is_open, t.note
FROM (SELECT
    unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(party_ids)::uuid[]) AS party_id,
    unnest(sqlc.arg(slot_orders)::smallint[]) AS slot_order, unnest(sqlc.arg(job_class_ids)::text[]) AS job_class_ids,
    unnest(sqlc.arg(min_levels)::smallint[]) AS min_level, unnest(sqlc.arg(max_levels)::smallint[]) AS max_level,
    unnest(sqlc.arg(is_requireds)::boolean[]) AS is_required, unnest(sqlc.arg(is_opens)::boolean[]) AS is_open,
    unnest(sqlc.arg(notes)::text[]) AS note
) AS t;

-- name: InsertNewPartyMembers :exec
-- 一次寫入多隊剛建立的成員（隊長與已指派者）。新隊伍沒有聊天，起點沿用資料表預設的 0。
INSERT INTO party.party_members (id, party_id, slot_id, character_id, role, exclusive, placeholder_label, joined_at, left_at, leave_reason)
SELECT t.id, t.party_id, t.slot_id, t.character_id, t.role, t.exclusive, NULL, t.joined_at, NULL, NULL
FROM (SELECT
    unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(party_ids)::uuid[]) AS party_id,
    unnest(sqlc.arg(slot_ids)::uuid[]) AS slot_id, unnest(sqlc.arg(character_ids)::uuid[]) AS character_id,
    unnest(sqlc.arg(roles)::text[]) AS role, unnest(sqlc.arg(exclusives)::boolean[]) AS exclusive,
    unnest(sqlc.arg(joined_ats)::timestamptz[]) AS joined_at
) AS t;
