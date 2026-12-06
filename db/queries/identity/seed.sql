-- 用途：寫入示範帳號（管理員、一般會員、訪客）與角色的冪等查詢與寫入。
-- 重複執行時略過已存在的列。

-- name: ExistsAccountByID :one
SELECT EXISTS (SELECT 1 FROM identity.accounts WHERE id = sqlc.arg(id))::boolean;

-- name: CountCharactersByCodes :one
SELECT count(*)
FROM identity.characters
WHERE code = ANY(sqlc.arg(codes)::text[]);

-- name: InsertDemoAccount :execrows
INSERT INTO identity.accounts (id, kind, is_admin, pin_hash, created_at)
VALUES (sqlc.arg(id), sqlc.arg(kind), sqlc.arg(is_admin), sqlc.narg(pin_hash), sqlc.arg(created_at))
ON CONFLICT (id) DO NOTHING;

-- name: InsertDemoCharacter :execrows
INSERT INTO identity.characters (
    id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at
)
VALUES (
    sqlc.arg(id), sqlc.arg(account_id), sqlc.narg(code), sqlc.arg(name),
    sqlc.arg(job_class_id), sqlc.arg(level), sqlc.arg(is_primary),
    sqlc.arg(created_at), sqlc.arg(created_at)
)
ON CONFLICT DO NOTHING;
