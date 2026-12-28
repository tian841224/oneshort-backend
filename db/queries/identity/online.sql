-- 用途：依線上工作階段的帳號與目前角色取得仍可公開的角色，跨分頁及裝置去重。

-- name: ListOnlineCharacters :many
-- 兩個陣列依相同位置配對，角色必須仍屬於該工作階段的帳號。
SELECT DISTINCT c.id, c.player_code, c.name, c.job_class_id, c.level
FROM (
    SELECT unnest(sqlc.arg(account_ids)::uuid[]) AS account_id, unnest(sqlc.arg(character_ids)::uuid[]) AS character_id
) AS s
JOIN identity.accounts AS a ON a.id = s.account_id
JOIN identity.character_profiles_v AS c
    ON c.id = s.character_id AND c.account_id = s.account_id
WHERE a.guest_expired_at IS NULL
  AND a.merged_into IS NULL
  AND c.deleted_at IS NULL
  -- 名稱或玩家代碼任一包含搜尋字串即符合。代碼比對前去掉搜尋字串開頭的 #。
  -- 沒有代碼的角色只能由名稱比中。
  AND (sqlc.narg(q)::text IS NULL
      OR strpos(lower(c.name), lower(sqlc.narg(q))) > 0
      OR strpos(lower(c.player_code), ltrim(lower(sqlc.narg(q)), '#')) > 0)
  AND (sqlc.narg(job_class_id)::smallint IS NULL OR c.job_class_id = sqlc.narg(job_class_id))
  AND (sqlc.narg(min_level)::smallint IS NULL OR c.level >= sqlc.narg(min_level))
  AND (sqlc.narg(max_level)::smallint IS NULL OR c.level <= sqlc.narg(max_level))
  AND (sqlc.narg(after_id)::uuid IS NULL OR c.id > sqlc.narg(after_id))
ORDER BY c.id
LIMIT sqlc.narg(page_limit)::integer;
