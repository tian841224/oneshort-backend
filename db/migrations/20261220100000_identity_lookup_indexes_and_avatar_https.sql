-- 用途：補上 identity 外鍵查找用的部分索引，讓刪除角色或帳號時連帶處理 session 目前角色、封禁者與解除者不必掃全表；
-- 並要求角色頭像連結必須是 https。協定名稱不分大小寫，與程式檢查連結的方式相同。

-- +goose Up
CREATE INDEX sessions_current_character_id_idx ON identity.sessions (current_character_id)
    WHERE current_character_id IS NOT NULL;

CREATE INDEX bans_banned_by_idx ON identity.bans (banned_by)
    WHERE banned_by IS NOT NULL;

CREATE INDEX bans_lifted_by_idx ON identity.bans (lifted_by)
    WHERE lifted_by IS NOT NULL;

ALTER TABLE identity.characters
    DROP CONSTRAINT characters_avatar_url_ck,
    ADD CONSTRAINT characters_avatar_url_ck CHECK (
        avatar_url IS NULL OR (avatar_url ILIKE 'https://%' AND char_length(avatar_url) BETWEEN 9 AND 512)
    );

-- +goose Down
ALTER TABLE identity.characters
    DROP CONSTRAINT characters_avatar_url_ck,
    ADD CONSTRAINT characters_avatar_url_ck CHECK (avatar_url IS NULL OR char_length(avatar_url) <= 512);

DROP INDEX identity.bans_lifted_by_idx;
DROP INDEX identity.bans_banned_by_idx;
DROP INDEX identity.sessions_current_character_id_idx;
