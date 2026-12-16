-- 用途：讀取入會設定，在公會鎖內管理職務、申請與交接，並提供隊伍授權所需的共用鎖。

-- name: GetGuildJoinSettings :one
SELECT join_mode, password_hash
FROM guild.guilds
WHERE id = sqlc.arg(guild_id) AND is_active;

-- name: GetActiveGuildForShare :one
SELECT id
FROM guild.guilds
WHERE id = sqlc.arg(id) AND is_active
FOR SHARE;

-- name: ListMemberRolesForShare :many
SELECT gm.account_id, gm.role
FROM guild.guild_members AS gm
WHERE gm.guild_id = sqlc.arg(guild_id) AND gm.account_id = ANY(sqlc.arg(account_ids)::uuid[])
  AND EXISTS (SELECT 1 FROM identity.member_accounts_v AS a WHERE a.id = gm.account_id)
ORDER BY gm.account_id
FOR SHARE OF gm;

-- name: ListMemberRolesForUpdate :many
SELECT gm.account_id, gm.role
FROM guild.guild_members AS gm
WHERE gm.guild_id = sqlc.arg(guild_id) AND gm.account_id = ANY(sqlc.arg(account_ids)::uuid[])
  AND EXISTS (SELECT 1 FROM identity.member_accounts_v AS a WHERE a.id = gm.account_id)
ORDER BY gm.account_id
FOR UPDATE OF gm;

-- 會長離開時先定位接任者，與離會者一起按主鍵順序上鎖。
-- name: FindGuildSuccessor :one
SELECT gm.account_id
FROM guild.guild_members AS gm
WHERE gm.guild_id = sqlc.arg(guild_id) AND gm.account_id <> sqlc.arg(account_id)
  AND EXISTS (SELECT 1 FROM identity.member_accounts_v AS a WHERE a.id = gm.account_id)
  AND EXISTS (
      SELECT 1 FROM guild.guild_members AS departing
      WHERE departing.guild_id = gm.guild_id
        AND departing.account_id = sqlc.arg(account_id)
        AND departing.role = 'LEADER'
  )
ORDER BY (gm.role = 'OFFICER') DESC, gm.joined_at, gm.account_id
LIMIT 1;

-- name: UpdateGuildMemberRole :execrows
UPDATE guild.guild_members
SET role = sqlc.arg(role)
WHERE guild_id = sqlc.arg(guild_id) AND account_id = sqlc.arg(account_id);

-- name: DeleteGuildMember :execrows
DELETE FROM guild.guild_members
WHERE guild_id = sqlc.arg(guild_id) AND account_id = sqlc.arg(account_id);

-- 同一公會至多有一名會長，逐一確認受影響公會都保有正式會員擔任會長。
-- name: HasGuildLeader :one
SELECT NOT EXISTS (
    SELECT unnest(sqlc.arg(guild_ids)::uuid[])
    EXCEPT
    SELECT gm.guild_id FROM guild.guild_members AS gm
    JOIN identity.member_accounts_v AS a ON a.id = gm.account_id
    WHERE gm.guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND gm.role = 'LEADER'
) AS ok;

-- name: InsertGuildJoinRequest :execrows
INSERT INTO guild.guild_join_requests (id, guild_id, account_id, status, created_at)
VALUES (sqlc.arg(id), sqlc.arg(guild_id), sqlc.arg(account_id), 'PENDING', sqlc.arg(created_at))
ON CONFLICT (guild_id, account_id) WHERE status = 'PENDING' DO NOTHING;

-- name: FindPendingGuildApplicant :one
SELECT account_id
FROM guild.guild_join_requests
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(id) AND status = 'PENDING';

-- name: GetPendingGuildJoinRequestForUpdate :one
SELECT account_id
FROM guild.guild_join_requests
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(id) AND status = 'PENDING'
FOR UPDATE;

-- name: UpdateGuildJoinRequest :one
-- 避免不同主機的時鐘誤差讓審核早於申請。核准時用同一時間登記會員。
UPDATE guild.guild_join_requests
SET status = sqlc.arg(status), reason = sqlc.narg(reason),
    decided_by = sqlc.arg(decided_by)::uuid, decided_at = GREATEST(sqlc.arg(decided_at)::timestamptz, created_at)
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(id) AND status = 'PENDING'
RETURNING decided_at::timestamptz AS review_time;

-- 直接加入只取消本人的待審申請，解散則取消整個公會的待審申請。
-- name: CancelGuildJoinRequests :exec
UPDATE guild.guild_join_requests
SET status = 'CANCELLED', decided_at = GREATEST(sqlc.arg(decided_at)::timestamptz, created_at)
WHERE guild_id = sqlc.arg(guild_id) AND status = 'PENDING'
  AND (sqlc.narg(account_id)::uuid IS NULL OR account_id = sqlc.narg(account_id)::uuid);
