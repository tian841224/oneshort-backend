-- 用途：移除會員帳號的管理權限、Telegram 系統帳號與更新編號，以及示範公告的建立紀錄。
-- 公告、跑馬燈、問題回報與封禁的內容都保留。

-- +goose Up
-- +goose StatementBegin
DO $$
DECLARE
    system_id CONSTANT uuid := '01900000-0000-7000-8000-000000000402';
BEGIN
    -- 先擋住新的外鍵參照，等既有寫入完成後才檢查。
    PERFORM 1 FROM identity.accounts WHERE id = system_id FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM moderation.bug_reports WHERE hidden_by = system_id)
       OR EXISTS (SELECT 1 FROM moderation.bug_report_visibility_log WHERE actor_id = system_id) THEN
        RAISE EXCEPTION '問題回報的隱藏紀錄仍引用系統帳號，無法移除';
    END IF;

    -- 系統帳號不該有登入方式或角色。條件不符代表它已被當成玩家帳號，保留資料並中止升版。
    -- 它發布的公告與跑馬燈會保留，作者由外鍵設為 NULL。
    DELETE FROM identity.accounts
    WHERE id = system_id AND kind = 'MEMBER' AND upgraded_at IS NULL
      AND pin_hash IS NULL AND merged_into IS NULL
      AND NOT EXISTS (SELECT 1 FROM identity.accounts WHERE merged_into = system_id)
      AND NOT EXISTS (SELECT 1 FROM identity.auth_identities WHERE account_id = system_id)
      AND NOT EXISTS (SELECT 1 FROM identity.characters WHERE account_id = system_id)
      AND NOT EXISTS (SELECT 1 FROM identity.sessions WHERE account_id = system_id);
    IF NOT FOUND THEN
        RAISE EXCEPTION '系統帳號已有玩家資料，無法移除';
    END IF;
END
$$;
-- +goose StatementEnd

ALTER TABLE identity.accounts
    DROP CONSTRAINT accounts_is_admin_ck,
    DROP COLUMN is_admin;

DROP TABLE moderation.telegram_updates;

-- 只刪除內容未修改的示範公告，改過內容的公告照常保留。
DELETE FROM moderation.announcements
WHERE id = '01900000-0000-7000-8000-000000000401'
  AND content = '歡迎來到 OneShort！你可以加入示範隊伍，或建立自己的隊伍招募夥伴。';
DROP TABLE moderation.demo_announcement_seed;

-- +goose Down
-- 原本的管理員名單、更新編號、公告作者與已刪除的示範公告無法還原。
CREATE TABLE moderation.demo_announcement_seed (
    singleton boolean NOT NULL,
    CONSTRAINT demo_announcement_seed_pk PRIMARY KEY (singleton),
    CONSTRAINT demo_announcement_seed_singleton_ck CHECK (singleton)
);
-- 示範公告仍在時補回建立紀錄，避免重跑示範資料時以相同 ID 重複新增。
INSERT INTO moderation.demo_announcement_seed (singleton)
SELECT true FROM moderation.announcements WHERE id = '01900000-0000-7000-8000-000000000401';

CREATE TABLE moderation.telegram_updates (
    update_id   bigint      NOT NULL,
    received_at timestamptz NOT NULL,
    CONSTRAINT telegram_updates_pk PRIMARY KEY (update_id),
    CONSTRAINT telegram_updates_id_ck CHECK (update_id > 0)
);
CREATE INDEX telegram_updates_received_idx ON moderation.telegram_updates (received_at, update_id);

ALTER TABLE identity.accounts
    ADD COLUMN is_admin boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT accounts_is_admin_ck CHECK (kind = 'MEMBER' OR NOT is_admin);

INSERT INTO identity.accounts (id, kind, is_admin, created_at)
VALUES ('01900000-0000-7000-8000-000000000402', 'MEMBER', true, '2026-12-15 16:51:27+00');
