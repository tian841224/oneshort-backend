-- 用途：guild 模組的寫入與鎖定查詢（建立、更新、解散公會及鎖定成員）。

-- name: InsertGuild :exec
INSERT INTO guild.guilds (
    id, name, description_html, icon_url, join_mode, password_hash,
    capacity, min_level, is_active, created_by, created_at, updated_at
) VALUES (
    sqlc.arg(id), sqlc.arg(name), sqlc.narg(description_html), sqlc.narg(icon_url),
    sqlc.arg(join_mode), sqlc.narg(password_hash), sqlc.narg(capacity),
    sqlc.arg(min_level), sqlc.arg(is_active), sqlc.narg(created_by),
    sqlc.arg(created_at), sqlc.arg(updated_at)
);

-- name: InsertGuildMember :exec
INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at)
VALUES (sqlc.arg(guild_id), sqlc.arg(account_id), sqlc.arg(role), sqlc.arg(joined_at));

-- name: GetGuildForUpdate :one
SELECT
    id, name, description_html, icon_url, join_mode, password_hash,
    capacity, min_level, is_active, created_by, created_at, updated_at, require_discord
FROM guild.guilds
WHERE id = sqlc.arg(id)
FOR UPDATE;

-- name: FindGuildMemberForShare :one
SELECT role, joined_at
FROM guild.guild_members
WHERE guild_id = sqlc.arg(guild_id) AND account_id = sqlc.arg(account_id)
FOR SHARE;

-- name: CountGuildMembers :one
SELECT count(*)::integer
FROM guild.active_members_v
WHERE guild_id = sqlc.arg(guild_id);

-- name: UpdateGuild :exec
UPDATE guild.guilds
SET name = sqlc.arg(name),
    description_html = sqlc.narg(description_html),
    icon_url = sqlc.narg(icon_url),
    join_mode = sqlc.arg(join_mode),
    password_hash = sqlc.narg(password_hash),
    capacity = sqlc.narg(capacity),
    min_level = sqlc.arg(min_level),
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id);

-- name: ListGuildMembersForUpdate :many
SELECT account_id, role
FROM guild.guild_members
WHERE guild_id = sqlc.arg(guild_id)
ORDER BY account_id ASC
FOR UPDATE;

-- name: DeactivateGuild :execrows
UPDATE guild.guilds
SET is_active = false,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND is_active;

-- name: DeleteAllGuildMembers :exec
DELETE FROM guild.guild_members
WHERE guild_id = sqlc.arg(guild_id);
