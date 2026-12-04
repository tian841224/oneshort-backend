-- 用途：GET /me 的讀取：帳號、目前角色、登入方式與 session 期限，從資料庫即時讀取。

-- name: FindMe :one
-- 只回傳仍有效的 session；沒有目前角色時角色欄位都是 NULL。
SELECT a.id AS account_id, a.kind, a.is_admin,
       (a.pin_hash IS NOT NULL)::boolean AS has_pin,
       EXISTS (
           SELECT 1 FROM identity.auth_identities AS i
           WHERE i.account_id = a.id AND i.provider = 'DISCORD'
       )::boolean AS has_discord,
       s.expires_at, s.absolute_expires_at,
       c.id AS character_id, c.code AS character_code, c.name AS character_name,
       c.job_class_id AS character_job_class_id, c.level AS character_level
FROM identity.sessions AS s
JOIN identity.accounts AS a ON a.id = s.account_id
LEFT JOIN identity.characters AS c ON c.id = s.current_character_id
WHERE s.id = sqlc.arg(session_id)
  AND s.revoked_at IS NULL
  AND s.expires_at > sqlc.arg(now);
