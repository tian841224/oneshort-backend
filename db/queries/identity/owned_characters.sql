-- 用途：一次鎖定帳號名下的指定角色，以最新狀態驗證能否共同建隊。

-- name: LockOwnedCharacters :many
SELECT id, deleted_at
FROM identity.characters
WHERE account_id = sqlc.arg(account_id) AND id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR UPDATE;
