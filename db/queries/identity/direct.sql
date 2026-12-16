-- 用途：找出可接收私訊的角色所屬帳號，或確認既有對話的帳號仍有可用角色。

-- name: FindDirectAccount :one
-- 開聊時指定角色，既有對話只需同帳號下仍有啟用角色。
SELECT a.id
FROM identity.accounts AS a
WHERE a.id = COALESCE(sqlc.narg(account_id)::uuid, (
    SELECT c.account_id FROM identity.characters AS c
    WHERE c.id = sqlc.narg(character_id)::uuid
))
  AND a.merged_into IS NULL AND a.guest_expired_at IS NULL
  AND EXISTS (
      SELECT 1 FROM identity.characters AS c
      WHERE c.account_id = a.id AND c.deleted_at IS NULL
        AND (sqlc.narg(character_id)::uuid IS NULL OR c.id = sqlc.narg(character_id))
  )
  AND (a.kind = 'MEMBER' OR EXISTS (
      SELECT 1 FROM identity.sessions AS s
      WHERE s.account_id = a.id AND s.revoked_at IS NULL AND s.expires_at > sqlc.arg(now)::timestamptz
  ))
  AND NOT EXISTS (
      SELECT 1 FROM identity.auth_identities AS i
      JOIN identity.bans AS b ON b.provider = i.provider AND b.subject = i.subject
      WHERE i.account_id = a.id AND b.lifted_at IS NULL
        AND (b.banned_until IS NULL OR b.banned_until > sqlc.arg(now)::timestamptz)
  );
