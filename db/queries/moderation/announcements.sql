-- 用途：依置頂與時間分頁讀取公告，在同一個寫入交易鎖定集合並更新公告。

-- name: LockAnnouncements :exec
-- 即使還沒有公告，覆寫主要公告、建立與清空也必須依序執行。
SELECT pg_advisory_xact_lock(1869835588, 1);

-- name: ListAnnouncements :many
-- 先在全站有效置頂中取最新三筆。第二組排除這三筆，第四筆起保留原置頂設定。
WITH featured AS (
    SELECT id, content, pinned, active, created_by, created_at
    FROM moderation.announcements
    WHERE active AND pinned
    ORDER BY created_at DESC, id DESC
    LIMIT 3
), timeline AS (
    SELECT a.id, a.content, a.pinned, a.active, a.created_by, a.created_at
    FROM moderation.announcements AS a
    WHERE (a.active OR sqlc.arg(include_inactive)::boolean)
      AND a.id NOT IN (SELECT f.id FROM featured AS f)
      AND (a.created_at, a.id) < (COALESCE(sqlc.narg(before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
    ORDER BY a.created_at DESC, a.id DESC
    LIMIT sqlc.arg(page_limit)
)
SELECT f.id, f.content, f.pinned, f.active, f.created_by, f.created_at, true AS is_top
FROM featured AS f
WHERE sqlc.arg(include_top)::boolean
  AND (f.created_at, f.id) < (COALESCE(sqlc.narg(top_before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
UNION ALL
SELECT t.id, t.content, t.pinned, t.active, t.created_by, t.created_at, false AS is_top
FROM timeline AS t
ORDER BY is_top DESC, created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);

-- name: GetLatestAnnouncement :one
SELECT * FROM moderation.announcements
WHERE active
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: GetLatestAnnouncementForUpdate :one
SELECT * FROM moderation.announcements
WHERE active
ORDER BY created_at DESC, id DESC
LIMIT 1
FOR UPDATE;

-- name: GetAnnouncementForUpdate :one
SELECT * FROM moderation.announcements WHERE id = $1 FOR UPDATE;

-- name: InsertAnnouncement :one
INSERT INTO moderation.announcements (id, content, pinned, active, created_by, created_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: UpdateAnnouncement :one
UPDATE moderation.announcements
SET content = $2, pinned = $3, active = $4
WHERE id = $1
RETURNING *;

-- name: DeleteAnnouncement :one
DELETE FROM moderation.announcements WHERE id = $1 RETURNING active;

-- name: DeleteAllAnnouncements :one
WITH removed AS (
    DELETE FROM moderation.announcements RETURNING active
)
SELECT EXISTS (SELECT 1 FROM removed WHERE active) AS had_public;

-- name: InsertDemoAnnouncementSeed :execrows
INSERT INTO moderation.demo_announcement_seed (singleton) VALUES (true) ON CONFLICT DO NOTHING;
