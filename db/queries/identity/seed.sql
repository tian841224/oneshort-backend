-- 用途：寫入示範帳號（管理員、一般會員、訪客）與角色的冪等查詢與寫入。
-- 重複執行時略過已存在的列。

-- name: CountCharactersByCodes :one
SELECT count(*)
FROM identity.characters
WHERE code = ANY(sqlc.arg(codes)::text[]);

-- name: InsertDemoAccount :execrows
INSERT INTO identity.accounts (id, kind, is_admin, pin_hash, created_at)
VALUES (sqlc.arg(id), sqlc.arg(kind), sqlc.arg(is_admin), sqlc.narg(pin_hash), sqlc.arg(created_at))
ON CONFLICT ON CONSTRAINT accounts_pk DO NOTHING;

-- name: DeleteIncompleteDemoAccount :execrows
-- 僅供同一交易內剛建立、卻未能建立全部角色的示範帳號使用，角色隨帳號刪除。
DELETE FROM identity.accounts
WHERE id = sqlc.arg(id) AND created_at = sqlc.arg(created_at);

-- name: InsertDemoCharacter :execrows
INSERT INTO identity.characters (
    id, account_id, code, player_code, name, job_class_id, level, is_primary, created_at, updated_at
)
VALUES (
    sqlc.arg(id), sqlc.arg(account_id), sqlc.narg(code), sqlc.narg(player_code), sqlc.arg(name),
    sqlc.arg(job_class_id), sqlc.arg(level), sqlc.arg(is_primary),
    sqlc.arg(created_at), sqlc.arg(created_at)
)
ON CONFLICT DO NOTHING;
