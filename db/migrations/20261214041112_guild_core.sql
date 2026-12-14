-- 用途：建立 guild 核心 schema（guild.guilds 與 guild.guild_members），並補上 party.parties.guild_id 的外鍵與索引。
-- 時間欄位不設預設值，一律由程式以注入的 clock 寫入。
-- 約束命名規則：<資料表>_<欄位或用途>_<pk|fk|uq|ck|ex|idx>。

-- +goose Up
CREATE SCHEMA guild;

-- 公會主表。停用後 is_active 改為 false 並清除現有成員，不直接刪除主表列（保留隊伍引用與歷史一致）。
CREATE TABLE guild.guilds (
    id               uuid        NOT NULL,
    name             text        NOT NULL,
    description_html text,
    icon_url         text,
    join_mode        text        NOT NULL,
    password_hash    text,
    capacity         integer,
    min_level        smallint    NOT NULL,
    is_active        boolean     NOT NULL,
    created_by       uuid,
    created_at       timestamptz NOT NULL,
    updated_at       timestamptz NOT NULL,
    CONSTRAINT guilds_pk PRIMARY KEY (id),
    CONSTRAINT guilds_created_by_fk FOREIGN KEY (created_by) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT guilds_name_ck CHECK (char_length(name) BETWEEN 1 AND 64),
    CONSTRAINT guilds_description_html_ck CHECK (
        description_html IS NULL OR char_length(description_html) BETWEEN 1 AND 4000
    ),
    CONSTRAINT guilds_icon_url_ck CHECK (
        icon_url IS NULL OR (icon_url LIKE 'https://%' AND char_length(icon_url) BETWEEN 9 AND 512)
    ),
    CONSTRAINT guilds_join_mode_ck CHECK (join_mode IN ('OPEN', 'PASSWORD', 'APPROVAL')),
    CONSTRAINT guilds_password_hash_ck CHECK ((join_mode = 'PASSWORD') = (password_hash IS NOT NULL)),
    CONSTRAINT guilds_capacity_ck CHECK (capacity IS NULL OR capacity BETWEEN 1 AND 500),
    CONSTRAINT guilds_min_level_ck CHECK (min_level BETWEEN 0 AND 200)
);
-- 公開列表依建立時間新到舊排序（keyset 分頁）只查有效公會。
CREATE INDEX guilds_active_list_idx ON guild.guilds (created_at DESC, id DESC) WHERE is_active;
-- 帳號清除時處理 created_by 外鍵。
CREATE INDEX guilds_created_by_idx ON guild.guilds (created_by) WHERE created_by IS NOT NULL;

-- 公會成員。同一公會最多只有一位 LEADER（部分唯一索引）。
CREATE TABLE guild.guild_members (
    guild_id   uuid        NOT NULL,
    account_id uuid        NOT NULL,
    role       text        NOT NULL,
    joined_at  timestamptz NOT NULL,
    CONSTRAINT guild_members_pk PRIMARY KEY (guild_id, account_id),
    CONSTRAINT guild_members_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_members_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT guild_members_role_ck CHECK (role IN ('LEADER', 'OFFICER', 'MEMBER'))
);
CREATE UNIQUE INDEX guild_members_leader_uq ON guild.guild_members (guild_id) WHERE role = 'LEADER';
CREATE INDEX guild_members_account_id_idx ON guild.guild_members (account_id);
CREATE INDEX guild_members_officers_idx ON guild.guild_members (guild_id, joined_at ASC) WHERE role IN ('LEADER', 'OFFICER');

-- 補上隊伍表 guild_id 外鍵與索引（刪除公會受 RESTRICT 保護）。
ALTER TABLE party.parties
    ADD CONSTRAINT parties_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE RESTRICT;
CREATE INDEX parties_guild_id_idx ON party.parties (guild_id) WHERE guild_id IS NOT NULL;

-- +goose Down
DROP INDEX party.parties_guild_id_idx;
ALTER TABLE party.parties DROP CONSTRAINT parties_guild_id_fk;
DROP SCHEMA guild CASCADE;
