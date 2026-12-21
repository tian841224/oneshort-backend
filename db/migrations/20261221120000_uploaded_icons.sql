-- 用途：分開保存使用者上傳的角色與公會圖示，列表只讀版本。舊網址欄位保留供降版使用。

-- +goose Up
CREATE TABLE identity.character_icons (
    character_id uuid NOT NULL,
    content_type text NOT NULL,
    data bytea NOT NULL,
    version text GENERATED ALWAYS AS (encode(sha256(data), 'hex')) STORED NOT NULL,
    CONSTRAINT character_icons_pk PRIMARY KEY (character_id),
    CONSTRAINT character_icons_character_id_fk FOREIGN KEY (character_id) REFERENCES identity.characters (id) ON DELETE CASCADE,
    CONSTRAINT character_icons_content_type_ck CHECK (content_type IN ('image/png', 'image/jpeg', 'image/gif', 'image/webp')),
    CONSTRAINT character_icons_data_ck CHECK (octet_length(data) BETWEEN 1 AND 524288)
);

CREATE TABLE guild.guild_icons (
    guild_id uuid NOT NULL,
    content_type text NOT NULL,
    data bytea NOT NULL,
    version text GENERATED ALWAYS AS (encode(sha256(data), 'hex')) STORED NOT NULL,
    CONSTRAINT guild_icons_pk PRIMARY KEY (guild_id),
    CONSTRAINT guild_icons_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_icons_content_type_ck CHECK (content_type IN ('image/png', 'image/jpeg', 'image/gif', 'image/webp')),
    CONSTRAINT guild_icons_data_ck CHECK (octet_length(data) BETWEEN 1 AND 524288)
);

-- +goose Down
-- 先等候並行上傳完成，檢查後到降版結束前禁止新增圖示。
LOCK TABLE identity.character_icons, guild.guild_icons IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM identity.character_icons) OR EXISTS (SELECT 1 FROM guild.guild_icons) THEN
        RAISE EXCEPTION 'uploaded icons still exist';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE guild.guild_icons;
DROP TABLE identity.character_icons;
