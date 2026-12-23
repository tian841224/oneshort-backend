-- 用途：GET /me 的讀取：帳號、目前角色與登入方式。session 期限與目前角色的 ID 由呼叫端從 Redis 取得。

-- name: FindMe :one
-- 帳號已結束、已被合併或種類已改變時查不到；沒有目前角色或目前角色已停用時角色欄位都是 NULL。
SELECT a.id AS account_id, a.kind, a.account_name,
       (a.pin_hash IS NOT NULL)::boolean AS has_pin,
       EXISTS (
           SELECT 1 FROM identity.auth_identities AS i
           WHERE i.account_id = a.id AND i.provider = 'DISCORD'
       )::boolean AS has_discord,
       c.id AS character_id, c.player_code, c.name AS character_name,
       c.job_class_id AS character_job_class_id, c.level AS character_level,
       c.updated_at AS character_updated_at, ic.version AS icon_version
FROM identity.accounts AS a
LEFT JOIN identity.characters AS c
    ON c.id = sqlc.arg(character_id) AND c.account_id = a.id AND c.deleted_at IS NULL
LEFT JOIN identity.character_icons AS ic ON ic.character_id = c.id
WHERE a.id = sqlc.arg(account_id)
  AND a.kind = sqlc.arg(kind)
  AND a.guest_expired_at IS NULL
  AND a.merged_into IS NULL;
