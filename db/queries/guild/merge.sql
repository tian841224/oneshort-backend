-- 用途：按主鍵順序鎖定帳號合併影響的公會及成員，批次搬移資格、待審申請與公告署名。

-- 來源可能已經離會，仍要更新署名。帳號與角色已鎖定，取得公會鎖後再重讀會員資格及申請。
-- name: LockMergeGuilds :many
SELECT g.id, g.is_active
FROM guild.guilds AS g
WHERE g.id IN (
    SELECT gm.guild_id FROM guild.guild_members AS gm WHERE gm.account_id = sqlc.arg(source_id)::uuid
    UNION ALL
    SELECT r.guild_id FROM guild.guild_join_requests AS r WHERE r.account_id = sqlc.arg(source_id)::uuid AND r.status = 'PENDING'
    UNION ALL
    SELECT a.guild_id FROM guild.guild_announcements AS a WHERE a.author_account_id = sqlc.arg(source_id)::uuid
)
ORDER BY g.id
FOR UPDATE OF g;

-- name: LockMergeGuildMembers :many
SELECT guild_id, account_id, role, joined_at
FROM guild.guild_members
WHERE guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND account_id = ANY(sqlc.arg(account_ids)::uuid[])
ORDER BY guild_id, account_id
FOR UPDATE;

-- name: LockMergeJoinRequests :many
SELECT id, guild_id, account_id
FROM guild.guild_join_requests
WHERE guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND account_id = ANY(sqlc.arg(account_ids)::uuid[])
  AND status = 'PENDING'
ORDER BY id
FOR UPDATE;

-- 先移除來源資格，再讓目標承接會長，避免同公會短暫出現兩位會長。
-- name: DeleteMergeGuildMembers :exec
DELETE FROM guild.guild_members
WHERE guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND account_id = sqlc.arg(source_id);

-- name: UpsertMergeGuildMembers :exec
INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at)
SELECT unnest(sqlc.arg(guild_ids)::uuid[]), sqlc.arg(target_id)::uuid,
       unnest(sqlc.arg(roles)::text[]), unnest(sqlc.arg(joined_ats)::timestamptz[])
ON CONFLICT ON CONSTRAINT guild_members_pk DO UPDATE
SET role = EXCLUDED.role, joined_at = EXCLUDED.joined_at;

-- name: CancelMergeJoinRequests :exec
UPDATE guild.guild_join_requests
SET status = 'CANCELLED', decided_at = GREATEST(sqlc.arg(decided_at)::timestamptz, created_at)
WHERE guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND id = ANY(sqlc.arg(request_ids)::uuid[])
  AND account_id = ANY(sqlc.arg(account_ids)::uuid[]) AND status = 'PENDING';

-- name: TransferMergeJoinRequests :exec
UPDATE guild.guild_join_requests
SET account_id = sqlc.arg(target_id)
WHERE guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND id = ANY(sqlc.arg(request_ids)::uuid[])
  AND account_id = sqlc.arg(source_id) AND status = 'PENDING';

-- name: TransferGuildAnnouncementAuthors :many
UPDATE guild.guild_announcements
SET author_account_id = sqlc.arg(target_id)::uuid
WHERE guild_id = ANY(sqlc.arg(guild_ids)::uuid[]) AND author_account_id = sqlc.arg(source_id)::uuid
RETURNING guild_id, id;
