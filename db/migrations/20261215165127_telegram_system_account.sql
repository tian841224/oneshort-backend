-- 用途：為 Telegram 建立沒有登入方式的系統管理員，讓公告與跑馬燈保留獨立作者。

-- +goose Up
-- 固定 ID 已被占用時讓主鍵擋下整筆升版，不改寫既有帳號。
INSERT INTO identity.accounts (id, kind, is_admin, created_at)
VALUES ('01900000-0000-7000-8000-000000000402', 'MEMBER', true, '2026-12-15 16:51:27+00');

-- +goose Down
-- +goose StatementBegin
DO $$
DECLARE
    system_id CONSTANT uuid := '01900000-0000-7000-8000-000000000402';
BEGIN
    -- 先擋住新外鍵，等既有寫入完成後才重讀。直接刪帳號會讓作者欄位變成 NULL。
    PERFORM 1 FROM identity.accounts WHERE id = system_id FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM moderation.announcements WHERE created_by = system_id)
       OR EXISTS (SELECT 1 FROM moderation.notices WHERE created_by = system_id) THEN
        RAISE EXCEPTION 'Telegram 系統管理員仍是公告或跑馬燈的作者，無法降版';
    END IF;

    DELETE FROM identity.accounts
    WHERE id = system_id AND kind = 'MEMBER' AND is_admin
      AND created_at = '2026-12-15 16:51:27+00' AND upgraded_at IS NULL
      AND pin_hash IS NULL AND merged_into IS NULL
      AND NOT EXISTS (SELECT 1 FROM identity.accounts WHERE merged_into = system_id)
      AND NOT EXISTS (SELECT 1 FROM identity.auth_identities WHERE account_id = system_id)
      AND NOT EXISTS (SELECT 1 FROM identity.characters WHERE account_id = system_id)
      AND NOT EXISTS (SELECT 1 FROM identity.sessions WHERE account_id = system_id);
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Telegram 系統帳號已變更，無法降版';
    END IF;
END
$$;
-- +goose StatementEnd
