-- 用途：分批選取閒置候選，鎖定後重讀活動與聊天時間，更新提醒階段。

-- name: ListLifecycleCandidates :many
-- 只挑出到達計時門檻的隊伍。已提醒的隊伍也要能在有新聊天時提早恢復。
SELECT p.id, p.status, p.last_activity_at
FROM party.parties AS p
WHERE p.scope = 'PUBLIC' AND p.status IN ('RECRUITING', 'ACTIVE', 'HIDDEN')
  AND (p.hidden_reason IS NULL OR p.hidden_reason = 'IDLE')
  AND (p.status, p.last_activity_at, p.id) >
      (sqlc.arg(after_status)::text, sqlc.arg(after_at)::timestamptz, sqlc.arg(after_id)::uuid)
  AND p.last_activity_at <= sqlc.arg(warn_before)::timestamptz
  AND (p.scheduled_at IS NULL OR p.scheduled_at <= sqlc.arg(warn_before))
  AND (p.idle_stage IS NULL
       OR (p.idle_stage = 'WARNED' AND p.last_activity_at <= sqlc.arg(final_before)::timestamptz
           AND (p.scheduled_at IS NULL OR p.scheduled_at <= sqlc.arg(final_before)))
       OR (p.idle_stage = 'FINAL_WARNED' AND p.updated_at <= sqlc.arg(close_before)::timestamptz)
       OR EXISTS (
          SELECT 1 FROM messaging.party_chat_activity_v AS chat
          WHERE chat.party_id = p.id AND chat.created_at > p.last_activity_at
       ))
ORDER BY p.status, p.last_activity_at, p.id
LIMIT sqlc.arg(batch_size);

-- name: LockLifecycleParty :one
SELECT id, kind, scope, timing, status, hidden_reason, idle_stage, last_activity_at, scheduled_at, updated_at
FROM party.parties
WHERE id = sqlc.arg(id) AND scope = 'PUBLIC'
    AND status IN ('RECRUITING', 'ACTIVE', 'HIDDEN')
    AND (hidden_reason IS NULL OR hidden_reason = 'IDLE')
FOR UPDATE SKIP LOCKED;

-- name: LastPartyChatAt :one
SELECT created_at FROM messaging.party_chat_activity_v
WHERE party_id = sqlc.arg(party_id)
ORDER BY created_at DESC, message_id DESC
LIMIT 1;

-- name: RecordPartyChatActivity :exec
-- 補記公開隊伍的活動不改版本或更新時間。
UPDATE party.parties SET last_activity_at = sqlc.arg(last_activity_at) WHERE id = sqlc.arg(id);

-- name: WarnIdleParty :one
UPDATE party.parties
SET status = 'HIDDEN', hidden_reason = 'IDLE', idle_stage = sqlc.arg(stage)::text,
    last_activity_at = sqlc.arg(last_activity_at), updated_at = sqlc.arg(now), revision = revision + 1
WHERE id = sqlc.arg(id)
RETURNING revision;

-- name: ListIdleRecipients :many
SELECT DISTINCT c.account_id
FROM party.party_members AS m
JOIN identity.character_profiles_v AS c ON c.id = m.character_id
WHERE m.party_id = sqlc.arg(party_id) AND m.left_at IS NULL
  AND (NOT sqlc.arg(leader_only)::boolean OR m.role = 'LEADER')
ORDER BY c.account_id;
