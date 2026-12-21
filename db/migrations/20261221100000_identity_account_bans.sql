-- 用途：分開記錄平台帳號與 Discord 身分的封禁，登入與私訊共用目前帳號對應的封禁。
-- +goose Up
ALTER TABLE identity.bans
    ADD COLUMN account_id uuid,
    ALTER COLUMN subject DROP NOT NULL,
    DROP CONSTRAINT bans_provider_ck,
    ADD CONSTRAINT bans_provider_ck CHECK (provider IN ('DISCORD', 'ACCOUNT')),
    ADD CONSTRAINT bans_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE RESTRICT,
    ADD CONSTRAINT bans_target_ck CHECK (
        (provider = 'DISCORD' AND subject IS NOT NULL AND account_id IS NULL)
        OR (provider = 'ACCOUNT' AND subject IS NULL AND account_id IS NOT NULL)
    );

CREATE INDEX bans_account_id_idx ON identity.bans (account_id) WHERE account_id IS NOT NULL;

-- 期限由查詢端依注入的時間判斷。未綁定 Discord 的會員也能對應平台帳號封禁。
CREATE VIEW identity.unlifted_account_bans_v AS
SELECT i.account_id, b.banned_until
FROM identity.auth_identities AS i
JOIN identity.bans AS b ON b.provider = i.provider AND b.subject = i.subject
WHERE b.lifted_at IS NULL
UNION ALL
SELECT account_id, banned_until
FROM identity.bans
WHERE account_id IS NOT NULL AND lifted_at IS NULL;

-- +goose Down
-- 只要還有平台帳號封禁，恢復 subject 的非空限制就會使整筆降版回滾，保留所有紀錄。
DROP VIEW identity.unlifted_account_bans_v;
ALTER TABLE identity.bans ALTER COLUMN subject SET NOT NULL;
DROP INDEX identity.bans_account_id_idx;
ALTER TABLE identity.bans
    DROP CONSTRAINT bans_target_ck,
    DROP CONSTRAINT bans_account_id_fk,
    DROP CONSTRAINT bans_provider_ck,
    ADD CONSTRAINT bans_provider_ck CHECK (provider IN ('DISCORD')),
    DROP COLUMN account_id;
