-- 用途：隊長調整席位順序、條件、成員位置及手動佔位。所有操作先鎖住隊伍。
-- name: UpdateSlot :exec
UPDATE party.party_slots
SET slot_order = sqlc.arg(slot_order), job_class_ids = sqlc.arg(job_class_ids), min_level = sqlc.narg(min_level),
    max_level = sqlc.narg(max_level), is_required = sqlc.arg(is_required), is_open = sqlc.arg(is_open), note = sqlc.arg(note)
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id);

-- name: MovePartyMember :execrows
-- 保留成員身分、入隊時間與活動佔用，手動佔位可同時改名。
UPDATE party.party_members
SET slot_id = sqlc.arg(slot_id), placeholder_label = sqlc.narg(placeholder_label)
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id) AND left_at IS NULL;

-- name: DeleteSlot :exec
DELETE FROM party.party_slots WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id);

-- name: CloseSlotGap :exec
UPDATE party.party_slots SET slot_order = slot_order - 1
WHERE party_id = sqlc.arg(party_id) AND slot_order > sqlc.arg(slot_order);

-- name: InsertPlaceholder :exec
INSERT INTO party.party_members (id, party_id, slot_id, role, exclusive, placeholder_label, joined_at)
VALUES (sqlc.arg(id), sqlc.arg(party_id), sqlc.arg(slot_id), 'MEMBER', false, sqlc.arg(placeholder_label), sqlc.arg(joined_at));

-- name: RenamePlaceholder :exec
UPDATE party.party_members SET placeholder_label = sqlc.arg(placeholder_label)
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id) AND character_id IS NULL AND left_at IS NULL;

-- name: EndPlaceholder :exec
-- 主機時鐘誤差不得使手動佔位的離開時間早於加入時間。
UPDATE party.party_members SET left_at = GREATEST(sqlc.narg(left_at)::timestamptz, joined_at), leave_reason = 'REMOVED_BY_EDIT'
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id) AND character_id IS NULL AND left_at IS NULL;
