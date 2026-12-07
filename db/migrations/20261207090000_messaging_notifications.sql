-- 用途：建立 messaging schema，包含個人通知表 messaging.notifications 與通知偏好設定表 messaging.notification_preferences，
-- 並建立列表 keyset 分頁、未讀數、7 天保留清除與角色關聯所需索引。
-- 時間欄位不設預設值，一律由程式以注入的 clock 寫入。
-- 約束命名規則：<資料表>_<欄位或用途>_<pk|fk|uq|ck|ex|idx>。

-- +goose Up
CREATE SCHEMA messaging;

-- 個人通知：屬於帳號（會員與訪客皆可擁有），建立後保留 7 天由排程清除。
-- actor_character_id 記錄觸發通知的角色，讀取時透過 identity.character_profiles_v 取得最新角色資料。
CREATE TABLE messaging.notifications (
    id                 uuid        NOT NULL,
    account_id         uuid        NOT NULL,
    type               text        NOT NULL,
    data               jsonb       NOT NULL,
    actor_character_id uuid,
    read_at            timestamptz,
    created_at         timestamptz NOT NULL,
    CONSTRAINT notifications_pk PRIMARY KEY (id),
    CONSTRAINT notifications_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT notifications_actor_character_id_fk FOREIGN KEY (actor_character_id) REFERENCES identity.characters (id) ON DELETE SET NULL,
    CONSTRAINT notifications_type_ck CHECK (type ~ '^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$'),
    CONSTRAINT notifications_data_ck CHECK (jsonb_typeof(data) = 'object')
);

-- 列表 keyset 分頁：依帳號按建立時間與主鍵降序查詢。
CREATE INDEX notifications_account_created_id_idx
    ON messaging.notifications (account_id, created_at DESC, id DESC);

-- 未讀數統計與批次標記已讀使用部分索引。
CREATE INDEX notifications_account_unread_idx
    ON messaging.notifications (account_id)
    WHERE read_at IS NULL;

-- 每小時 7 天保留清除工作依建立時間範圍掃描。
CREATE INDEX notifications_created_at_idx
    ON messaging.notifications (created_at);

-- 角色刪除或訪客合併更新觸發者角色時使用部分索引。
CREATE INDEX notifications_actor_character_id_idx
    ON messaging.notifications (actor_character_id)
    WHERE actor_character_id IS NOT NULL;

-- 通知偏好設定：沒有紀錄的帳號一律視為採用系統預設值（party_invites/application_status 開啟，discord_dm/marketing 關閉）。
CREATE TABLE messaging.notification_preferences (
    account_id         uuid        NOT NULL,
    party_invites      boolean     NOT NULL DEFAULT true,
    application_status boolean     NOT NULL DEFAULT true,
    discord_dm         boolean     NOT NULL DEFAULT false,
    marketing          boolean     NOT NULL DEFAULT false,
    updated_at         timestamptz NOT NULL,
    CONSTRAINT notification_preferences_pk PRIMARY KEY (account_id),
    CONSTRAINT notification_preferences_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE
);

-- +goose Down
DROP SCHEMA messaging CASCADE;
