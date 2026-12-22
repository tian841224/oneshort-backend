-- 用途：把快速登入的識別從角色移到帳號。註冊帳號與 PIN 必須同時存在，角色只保留公開的玩家代碼。

-- +goose Up
-- 先擋住寫入，避免檢查後又有帳號設定 PIN。
LOCK TABLE identity.accounts, identity.characters IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    -- 這些帳號只能用即將移除的角色代碼登入，不能替使用者決定註冊帳號。
    IF EXISTS (SELECT 1 FROM identity.accounts WHERE pin_hash IS NOT NULL) THEN
        RAISE EXCEPTION '仍有使用角色代碼登入的帳號，無法升版';
    END IF;
END
$$;
-- +goose StatementEnd
ALTER TABLE identity.accounts
    ADD COLUMN account_name text COLLATE "C",
    ADD CONSTRAINT accounts_account_name_ck CHECK (account_name ~ '^[A-Z0-9]{4,16}$'),
    ADD CONSTRAINT accounts_pin_account_name_ck CHECK ((pin_hash IS NULL) = (account_name IS NULL));
CREATE UNIQUE INDEX accounts_account_name_uq ON identity.accounts (account_name)
    WHERE account_name IS NOT NULL;

-- PostgreSQL 不能替換檢視的欄位，需連同引用它的訪客活動檢視一起重建。
DROP VIEW party.guest_activity_v;
DROP VIEW identity.character_profiles_v;
ALTER TABLE identity.characters DROP COLUMN code;
CREATE VIEW identity.character_profiles_v AS
SELECT c.id, c.account_id, a.kind AS account_kind, c.name, c.player_code,
       c.job_class_id, c.level, c.is_primary, c.deleted_at, c.created_at
FROM identity.characters c
JOIN identity.accounts a ON a.id = c.account_id;
CREATE VIEW party.guest_activity_v AS
SELECT c.account_id, a.party_id
FROM identity.character_profiles_v AS c
CROSS JOIN LATERAL (
    SELECT party_id FROM party.party_members WHERE character_id = c.id AND left_at IS NULL
    UNION ALL
    SELECT party_id FROM party.party_applications WHERE character_id = c.id AND status = 'PENDING'
    UNION ALL
    SELECT party_id FROM party.party_visitors WHERE character_id = c.id
    UNION ALL
    SELECT party_id FROM party.party_password_grants WHERE account_id = c.account_id
) AS a
WHERE c.account_kind = 'GUEST';

-- +goose Down
LOCK TABLE identity.accounts, identity.characters IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    -- 舊版只認得角色代碼，移除註冊帳號會讓這些會員無法登入。
    IF EXISTS (SELECT 1 FROM identity.accounts WHERE account_name IS NOT NULL) THEN
        RAISE EXCEPTION '仍有會員使用註冊帳號登入，無法降版';
    END IF;
END
$$;
-- +goose StatementEnd
DROP VIEW party.guest_activity_v;
DROP VIEW identity.character_profiles_v;
ALTER TABLE identity.characters
    ADD COLUMN code text,
    ADD CONSTRAINT characters_code_ck CHECK (code ~ '^[A-Z0-9]{1,8}$');
CREATE UNIQUE INDEX characters_code_uq ON identity.characters (code)
    WHERE code IS NOT NULL;
CREATE VIEW identity.character_profiles_v AS
SELECT c.id, c.account_id, a.kind AS account_kind, c.name, c.code,
       c.job_class_id, c.level, c.is_primary, c.deleted_at, c.created_at
FROM identity.characters c
JOIN identity.accounts a ON a.id = c.account_id;
CREATE VIEW party.guest_activity_v AS
SELECT c.account_id, a.party_id
FROM identity.character_profiles_v AS c
CROSS JOIN LATERAL (
    SELECT party_id FROM party.party_members WHERE character_id = c.id AND left_at IS NULL
    UNION ALL
    SELECT party_id FROM party.party_applications WHERE character_id = c.id AND status = 'PENDING'
    UNION ALL
    SELECT party_id FROM party.party_visitors WHERE character_id = c.id
    UNION ALL
    SELECT party_id FROM party.party_password_grants WHERE account_id = c.account_id
) AS a
WHERE c.account_kind = 'GUEST';
ALTER TABLE identity.accounts DROP COLUMN account_name;
