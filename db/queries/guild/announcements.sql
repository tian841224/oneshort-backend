-- 用途：讀寫指定公會的公告，並在編輯或刪除前鎖定公告確認作者。

-- 置頂只影響最近 50 則的顯示順序，較舊的公告在刪除後可以遞補。
-- name: ListGuildAnnouncements :many
SELECT id, guild_id, title, body_html, pinned, author_account_id, created_at, updated_at
FROM (
    SELECT id, guild_id, title, body_html, pinned, author_account_id, created_at, updated_at
    FROM guild.guild_announcements
    WHERE guild_id = sqlc.arg(guild_id)
    ORDER BY created_at DESC, id DESC
    LIMIT 50
) AS recent
ORDER BY pinned DESC, created_at DESC, id DESC;

-- name: InsertGuildAnnouncement :one
INSERT INTO guild.guild_announcements (
    id, guild_id, title, body_html, pinned, author_account_id, created_at, updated_at
) VALUES (
    sqlc.arg(id), sqlc.arg(guild_id), sqlc.arg(title), sqlc.arg(body_html),
    sqlc.arg(pinned), sqlc.arg(author_account_id), sqlc.arg(created_at), sqlc.arg(created_at)
)
RETURNING id, guild_id, title, body_html, pinned, author_account_id, created_at, updated_at;

-- name: GetGuildAnnouncementAuthorForUpdate :one
SELECT author_account_id
FROM guild.guild_announcements
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(id)
FOR UPDATE;

-- name: UpdateGuildAnnouncement :one
UPDATE guild.guild_announcements
SET title = COALESCE(sqlc.narg(title)::text, title),
    body_html = COALESCE(sqlc.narg(body_html)::text, body_html),
    pinned = COALESCE(sqlc.narg(pinned)::boolean, pinned),
    updated_at = GREATEST(sqlc.arg(updated_at)::timestamptz, updated_at)
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(id)
RETURNING id, guild_id, title, body_html, pinned, author_account_id, created_at, updated_at;

-- name: DeleteGuildAnnouncement :execrows
DELETE FROM guild.guild_announcements
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(id);
