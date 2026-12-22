-- 用途：開發環境免 PIN 建立／切換測試帳號與角色時使用的查詢與寫入。
-- 時間一律由程式以注入的 clock 傳入，資料表沒有預設值。

-- name: CreateDevMemberAccount :exec
INSERT INTO identity.accounts (id, kind, is_admin, account_name, pin_hash, created_at)
VALUES (sqlc.arg(id), 'MEMBER', sqlc.arg(is_admin), sqlc.arg(account_name), sqlc.arg(pin_hash), sqlc.arg(created_at));

-- name: SetAccountAdmin :execrows
UPDATE identity.accounts
SET is_admin = sqlc.arg(is_admin)
WHERE id = sqlc.arg(id)
  AND kind = 'MEMBER';
