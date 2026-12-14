-- 用途：以公會聊天原文的 SHA-256 雜湊核對重送，只儲存清洗後的 HTML。

-- +goose Up
-- 既有公會訊息無法還原原文，保留 NULL。新寫入的公會訊息一律需要雜湊。
ALTER TABLE messaging.chat_messages
    ADD COLUMN body_html_sha256 bytea,
    ADD CONSTRAINT chat_messages_body_html_sha256_ck CHECK (
        (channel_type = 'GUILD' AND body_html_sha256 IS NOT NULL AND octet_length(body_html_sha256) = 32)
        OR (channel_type <> 'GUILD' AND body_html_sha256 IS NULL)
    ) NOT VALID;

-- +goose Down
ALTER TABLE messaging.chat_messages
    DROP CONSTRAINT chat_messages_body_html_sha256_ck,
    DROP COLUMN body_html_sha256;
