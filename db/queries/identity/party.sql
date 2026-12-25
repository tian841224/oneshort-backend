-- 用途：跨模組批次鎖定角色及檢查登入方式。
-- name: LockCharacters :many
SELECT id, account_id, name, job_class_id, level, is_primary, created_at, updated_at, deleted_at, avatar_url, player_code, removed_at
FROM identity.characters
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR SHARE;

-- name: ListDiscordAccountIDs :many
SELECT DISTINCT account_id
FROM identity.auth_identities
WHERE account_id = ANY(sqlc.arg(ids)::uuid[]) AND provider = 'DISCORD';
