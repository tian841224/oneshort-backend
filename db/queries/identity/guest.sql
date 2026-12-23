-- 用途：建立訪客時在同一個交易內新增帳號與主角色。
-- 時間一律由程式以注入的 clock 傳入，資料表沒有預設值。

-- name: CreateGuestAccount :exec
INSERT INTO identity.accounts (id, kind, created_at)
VALUES (sqlc.arg(id), 'GUEST', sqlc.arg(created_at));

-- name: CreatePrimaryCharacter :exec
INSERT INTO identity.characters (id, account_id, name, job_class_id, level, is_primary, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(account_id), sqlc.arg(name), sqlc.arg(job_class_id), sqlc.arg(level), true,
        sqlc.arg(created_at), sqlc.arg(created_at));
