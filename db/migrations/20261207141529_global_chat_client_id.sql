-- 用途：以不隨發送角色改變的訊息識別碼去重，並保留角色外鍵清除所需索引。

-- +goose Up
ALTER TABLE messaging.chat_messages
    ADD CONSTRAINT chat_messages_client_msg_uq UNIQUE (client_msg_id),
    DROP CONSTRAINT chat_messages_sender_client_msg_uq;
CREATE INDEX chat_messages_sender_character_id_idx ON messaging.chat_messages (sender_character_id);

-- +goose Down
ALTER TABLE messaging.chat_messages
    ADD CONSTRAINT chat_messages_sender_client_msg_uq UNIQUE (sender_character_id, client_msg_id),
    DROP CONSTRAINT chat_messages_client_msg_uq;
DROP INDEX messaging.chat_messages_sender_character_id_idx;
