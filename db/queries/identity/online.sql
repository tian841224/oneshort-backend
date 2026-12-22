-- 用途：依即時連線的工作階段取得目前仍可公開的角色，跨分頁及裝置去重。

-- name: ListOnlineCharacters :many
SELECT DISTINCT c.id, c.player_code, c.name, c.job_class_id, c.level
FROM identity.sessions AS s
JOIN identity.accounts AS a ON a.id = s.account_id
JOIN identity.character_profiles_v AS c
    ON c.id = s.current_character_id AND c.account_id = s.account_id
WHERE s.id = ANY(sqlc.arg(session_ids)::uuid[])
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(now)
  AND a.guest_expired_at IS NULL
  AND a.merged_into IS NULL
  AND c.deleted_at IS NULL
  AND (sqlc.narg(name)::text IS NULL OR strpos(lower(c.name), lower(sqlc.narg(name))) > 0)
  AND (sqlc.narg(job_class_id)::smallint IS NULL OR c.job_class_id = sqlc.narg(job_class_id))
  AND (sqlc.narg(min_level)::smallint IS NULL OR c.level >= sqlc.narg(min_level))
  AND (sqlc.narg(max_level)::smallint IS NULL OR c.level <= sqlc.narg(max_level))
  AND (sqlc.narg(after_id)::uuid IS NULL OR c.id > sqlc.narg(after_id))
ORDER BY c.id
LIMIT sqlc.narg(page_limit)::integer;
