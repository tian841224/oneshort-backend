-- 用途：建立訪客時在同一個交易內新增帳號、主角色與 session。
-- 時間一律由程式以注入的 clock 傳入，資料表沒有預設值。訪客 session 沒有絕對上限（absolute_expires_at 為 NULL）。

-- name: CreateGuestAccount :exec
INSERT INTO identity.accounts (id, kind, created_at)
VALUES (sqlc.arg(id), 'GUEST', sqlc.arg(created_at));

-- name: CreatePrimaryCharacter :exec
INSERT INTO identity.characters (id, account_id, name, job_class_id, level, is_primary, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(account_id), sqlc.arg(name), sqlc.arg(job_class_id), sqlc.arg(level), true,
        sqlc.arg(created_at), sqlc.arg(created_at));

-- name: CreateSession :exec
INSERT INTO identity.sessions (
    id, token_hash, account_id, current_character_id, created_at, last_seen_at,
    expires_at, user_agent, ip
)
VALUES (
    sqlc.arg(id), sqlc.arg(token_hash), sqlc.arg(account_id), sqlc.arg(current_character_id),
    sqlc.arg(created_at), sqlc.arg(created_at), sqlc.arg(expires_at),
    sqlc.narg(user_agent), sqlc.narg(ip)
);
