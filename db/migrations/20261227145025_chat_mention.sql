-- 用途：保存大廳與隊伍聊天 tag 的角色。角色清除時只移除 tag 對象，保留訊息。

-- +goose Up
ALTER TABLE messaging.chat_messages
    ADD COLUMN mention_character_id uuid,
    ADD CONSTRAINT chat_messages_mention_character_id_fk FOREIGN KEY (mention_character_id) REFERENCES identity.characters (id) ON DELETE SET NULL,
    ADD CONSTRAINT chat_messages_mention_ck CHECK (
        mention_character_id IS NULL OR channel_type IN ('LOBBY', 'PARTY')
    );
-- 角色清除時要找出 tag 該角色的訊息，多數訊息沒有 tag 對象。
CREATE INDEX chat_messages_mention_character_id_idx ON messaging.chat_messages (mention_character_id)
    WHERE mention_character_id IS NOT NULL;

-- +goose Down
DROP INDEX messaging.chat_messages_mention_character_id_idx;
ALTER TABLE messaging.chat_messages
    DROP CONSTRAINT chat_messages_mention_ck,
    DROP CONSTRAINT chat_messages_mention_character_id_fk,
    DROP COLUMN mention_character_id;
