-- 用途：依置頂與時間分頁讀取有效公告。

-- name: ListAnnouncements :many
-- 先在全站有效置頂中取最新三筆。第二組排除這三筆，第四筆起保留原置頂設定。
WITH featured AS (
    SELECT id, content, pinned, created_at
    FROM moderation.announcements
    WHERE active AND pinned
    ORDER BY created_at DESC, id DESC
    LIMIT 3
), timeline AS (
    SELECT a.id, a.content, a.pinned, a.created_at
    FROM moderation.announcements AS a
    WHERE a.active
      AND a.id NOT IN (SELECT f.id FROM featured AS f)
      AND (a.created_at, a.id) < (COALESCE(sqlc.narg(before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
    ORDER BY a.created_at DESC, a.id DESC
    LIMIT sqlc.arg(page_limit)
)
SELECT f.id, f.content, f.pinned, f.created_at, true AS is_top
FROM featured AS f
WHERE sqlc.arg(include_top)::boolean
  AND (f.created_at, f.id) < (COALESCE(sqlc.narg(top_before_at)::timestamptz, 'infinity'::timestamptz), sqlc.arg(before_id)::uuid)
UNION ALL
SELECT t.id, t.content, t.pinned, t.created_at, false AS is_top
FROM timeline AS t
ORDER BY is_top DESC, created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);

-- name: GetLatestAnnouncement :one
SELECT id, content, pinned, created_at FROM moderation.announcements
WHERE active
ORDER BY created_at DESC, id DESC
LIMIT 1;
