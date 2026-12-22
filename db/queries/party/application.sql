-- 用途：申請、審核與取消的查詢。接受申請時一次鎖住受影響的隊伍集合（依 id 升序、單一語句），
-- 時間一律由程式以注入的 clock 傳入。

-- name: GetPartyForApply :one
-- 無鎖讀出申請前需要的隊伍資料，用來算出受影響的隊伍集合；交易內會鎖定後重讀。
SELECT id, kind, scope, guild_id, timing, status, requires_password, requires_approval, allow_unlinked
FROM party.parties
WHERE id = sqlc.arg(id);

-- name: IsPartyLeaderAccount :one
-- 帳號底下是否有角色是這支隊伍目前的隊長。
SELECT EXISTS (
    SELECT 1
    FROM party.party_members AS m
    JOIN identity.character_profiles_v AS c ON c.id = m.character_id
    WHERE m.party_id = sqlc.arg(party_id) AND m.role = 'LEADER' AND m.left_at IS NULL
      AND c.account_id = sqlc.arg(account_id)
);

-- name: ListOtherPendingImmediateParties :many
-- 帳號所有角色有待審申請的其他即時隊伍，含停用角色。
SELECT DISTINCT a.party_id
FROM party.party_applications AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
JOIN party.parties AS p ON p.id = a.party_id
WHERE c.account_id = ANY(sqlc.arg(account_ids)::uuid[]) AND a.status = 'PENDING'
  AND a.party_id <> sqlc.arg(party_id) AND p.timing = 'IMMEDIATE'
ORDER BY a.party_id;

-- name: ListOccupiedElsewhere :many
-- 持有帳號鎖後才檢查。排除本隊以允許同帳號多個角色一起入隊。
SELECT DISTINCT c.account_id
FROM identity.character_profiles_v AS c
JOIN party.party_members AS m ON m.character_id = c.id
WHERE c.account_id = ANY(sqlc.arg(account_ids)::uuid[])
  AND m.party_id <> sqlc.arg(party_id) AND m.left_at IS NULL AND m.exclusive
ORDER BY c.account_id;

-- name: LockParties :many
-- 以單一語句依 id 升序鎖住隊伍集合，鎖順序固定才不會死鎖。
SELECT id, kind, scope, guild_id, timing, status, hidden_reason, requires_password, password_ciphertext, requires_approval, allow_unlinked, revision
FROM party.parties
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: ListSlotOpenings :many
-- 依席位順序回傳席位、招募開關與目前是否有人佔用。
SELECT s.id, s.slot_order, s.job_class_ids, s.min_level, s.max_level, s.is_required, s.is_open,
       EXISTS (
           SELECT 1 FROM party.party_members AS m WHERE m.slot_id = s.id AND m.left_at IS NULL
       )::boolean AS occupied
FROM party.party_slots AS s
WHERE s.party_id = sqlc.arg(party_id)
ORDER BY s.slot_order;

-- name: IsCharacterMember :one
SELECT EXISTS (
    SELECT 1 FROM party.party_members
    WHERE party_id = sqlc.arg(party_id) AND character_id = sqlc.arg(character_id) AND left_at IS NULL
);

-- name: GetLeaderCharacter :one
-- 隊伍目前的隊長角色與其帳號。
SELECT c.id AS character_id, c.account_id
FROM party.party_members AS m
JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = sqlc.arg(party_id) AND m.role = 'LEADER' AND m.left_at IS NULL;

-- name: InsertApplication :exec
INSERT INTO party.party_applications (id, party_id, character_id, preferred_slot_id, status, cancel_reason, created_at, decided_at, decided_by)
VALUES (sqlc.arg(id), sqlc.arg(party_id), sqlc.arg(character_id), sqlc.narg(preferred_slot_id), 'PENDING', NULL, sqlc.arg(created_at), NULL, NULL);

-- name: GetApplication :one
-- 申請與申請角色的最新顯示資料（含帳號）。
SELECT a.id, a.party_id, a.character_id, a.preferred_slot_id, a.status, a.cancel_reason, a.created_at, a.decided_at,
       c.account_id, c.account_kind, c.name AS character_name, c.player_code AS character_player_code,
       c.job_class_id AS character_job_class_id, c.level AS character_level, c.deleted_at AS character_deleted_at
FROM party.party_applications AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
WHERE a.party_id = sqlc.arg(party_id) AND a.id = sqlc.arg(id);

-- name: ListPendingApplicants :many
-- 這支隊伍所有待審申請與申請角色的最新資料，依申請先後排序（接受後重新判斷時使用）。
SELECT a.id, a.character_id, a.preferred_slot_id, a.created_at,
       c.account_id, c.job_class_id AS character_job_class_id, c.level AS character_level
FROM party.party_applications AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
WHERE a.party_id = sqlc.arg(party_id) AND a.status = 'PENDING'
ORDER BY a.created_at, a.id;

-- name: ListPendingApplicationsPage :many
-- 管理者看的待審申請，依申請先後（created_at, id）升序 keyset 分頁。
SELECT a.id, a.party_id, a.character_id, a.preferred_slot_id, a.created_at,
       c.name AS character_name, c.player_code AS character_player_code,
       c.job_class_id AS character_job_class_id, c.level AS character_level
FROM party.party_applications AS a
JOIN identity.character_profiles_v AS c ON c.id = a.character_id
JOIN party.parties AS p ON p.id = a.party_id
WHERE a.party_id = sqlc.arg(party_id) AND a.status = 'PENDING'
  AND (p.scope = 'PUBLIC' OR EXISTS (
      SELECT 1 FROM guild.active_members_v AS gm
      WHERE gm.guild_id = p.guild_id AND gm.account_id = c.account_id
  ))
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL OR (a.created_at, a.id) > (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY a.created_at, a.id
LIMIT sqlc.arg(row_limit);

-- name: DecideApplication :execrows
-- 把待審申請改成已接受或已拒絕；已不是待審時沒有任何列被更新。
UPDATE party.party_applications
SET status = sqlc.arg(status), decided_at = sqlc.arg(decided_at), decided_by = sqlc.narg(decided_by)
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id) AND status = 'PENDING';

-- name: CancelApplication :execrows
UPDATE party.party_applications
SET status = 'CANCELLED', cancel_reason = sqlc.arg(cancel_reason), decided_at = sqlc.arg(decided_at)
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id) AND status = 'PENDING';

-- name: CancelPendingElsewhere :many
-- 僅傳入已鎖定、與帳號目前佔用的即時隊伍衝突的申請所在隊伍。
WITH cancelled AS (
    UPDATE party.party_applications AS a
    SET status = 'CANCELLED', cancel_reason = 'ACCEPTED_ELSEWHERE', decided_at = sqlc.arg(decided_at)
    WHERE a.status = 'PENDING' AND a.party_id = ANY(sqlc.arg(party_ids)::uuid[])
      AND a.character_id IN (
          SELECT c.id FROM identity.character_profiles_v AS c
          WHERE c.account_id = ANY(sqlc.arg(account_ids)::uuid[])
      )
    RETURNING a.id, a.party_id, a.character_id
)
SELECT x.id, x.party_id, c.account_id
FROM cancelled AS x JOIN identity.character_profiles_v AS c ON c.id = x.character_id
ORDER BY x.party_id, x.id;

-- name: RepointApplication :exec
UPDATE party.party_applications
SET preferred_slot_id = sqlc.narg(preferred_slot_id)
WHERE party_id = sqlc.arg(party_id) AND id = sqlc.arg(id) AND status = 'PENDING';

-- name: LockPartyChatMembers :exec
-- 先等持有成員共享鎖的發言提交，再由下一道語句讀取聊天起點。
SELECT id FROM party.party_members
WHERE party_id = sqlc.arg(party_id) AND left_at IS NULL AND character_id IS NOT NULL
ORDER BY id FOR UPDATE;

-- name: InsertMember :exec
-- 仍有同帳號的角色在隊時延續起點，其次沿用看房時的起點，否則排除本次入隊前已送出的所有訊息。
INSERT INTO party.party_members (id, party_id, slot_id, character_id, role, exclusive, quick_password_verified, joined_at, chat_after_id)
VALUES (sqlc.arg(id), sqlc.arg(party_id), sqlc.arg(slot_id), sqlc.arg(character_id), 'MEMBER',
        sqlc.arg(exclusive), sqlc.arg(quick_password_verified), sqlc.arg(joined_at),
        COALESCE((
            SELECT min(m.chat_after_id)
            FROM party.party_members m
            JOIN identity.character_profiles_v c ON c.id = m.character_id
            JOIN identity.character_profiles_v joining ON joining.account_id = c.account_id
            WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL AND joining.id = sqlc.arg(character_id)
        ), sqlc.narg(visit_chat_after_id)::bigint, (
            SELECT a.message_id FROM messaging.party_chat_activity_v a
            WHERE a.party_id = sqlc.arg(party_id) ORDER BY a.message_id DESC LIMIT 1
        ), 0));

-- name: UpdatePartyAfterActivity :one
-- 設定、名單或確認操作共用一個版本，聊天恢復時沿用最後發言的時間。
UPDATE party.parties
SET status = sqlc.arg(status), hidden_reason = sqlc.narg(hidden_reason), idle_stage = NULL,
    revision = revision + 1, last_activity_at = sqlc.arg(last_activity_at), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
RETURNING revision;

-- name: TouchPartyActivity :exec
UPDATE party.parties
SET last_activity_at = sqlc.arg(now), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: CountAccountKicks :one
-- 被踢紀錄按帳號累計，換角色不重設次數。
SELECT count(*) FROM party.party_members AS m
JOIN identity.character_profiles_v AS c ON c.id=m.character_id
WHERE m.party_id=sqlc.arg(party_id) AND c.account_id=sqlc.arg(account_id) AND m.leave_reason='KICKED';

-- name: AcceptPlacedCharacter :exec
UPDATE party.party_applications SET status='ACCEPTED', decided_at=sqlc.arg(decided_at)
WHERE party_id=sqlc.arg(party_id) AND character_id=sqlc.arg(character_id) AND status='PENDING';
