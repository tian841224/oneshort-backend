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
    sqlc.arg(requires_password), sqlc.narg(password_ciphertext), sqlc.arg(requires_approval), sqlc.arg(allow_unlinked), sqlc.arg(show_channel_on_card),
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
