-- 用途：建立聊天訊息資料表及其去重、查詢與清理索引。

-- +goose Up
CREATE TABLE messaging.chat_messages (
    id bigint GENERATED ALWAYS AS IDENTITY,
    channel_type text NOT NULL,
    channel_id uuid,
    sender_character_id uuid NOT NULL,
    client_msg_id uuid NOT NULL,
    body text,
    body_html text,
    created_at timestamptz NOT NULL,
    CONSTRAINT chat_messages_pk PRIMARY KEY (id),
    CONSTRAINT chat_messages_sender_character_id_fk FOREIGN KEY (sender_character_id) REFERENCES identity.characters (id) ON DELETE CASCADE,
    CONSTRAINT chat_messages_sender_client_msg_uq UNIQUE (sender_character_id, client_msg_id),
    CONSTRAINT chat_messages_channel_ck CHECK (
        (channel_type = 'LOBBY' AND channel_id IS NULL)
        OR (channel_type IN ('PARTY', 'GUILD') AND channel_id IS NOT NULL)
    ),
    CONSTRAINT chat_messages_body_ck CHECK (
        (channel_type = 'GUILD' AND body IS NULL AND body_html IS NOT NULL AND char_length(body_html) BETWEEN 1 AND 20000)
        -- 字數以 Go strings.TrimSpace 所使用的 Unicode 空白集合計算。
        OR (channel_type <> 'GUILD' AND body IS NOT NULL AND body_html IS NULL
            AND char_length(btrim(body, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000')) BETWEEN 1 AND 2000)
    )
);

CREATE INDEX chat_messages_channel_history_idx
    ON messaging.chat_messages (channel_type, channel_id, created_at DESC, id DESC);
CREATE INDEX chat_messages_retention_idx
    ON messaging.chat_messages (channel_type, created_at, id);

-- +goose Down
DROP TABLE messaging.chat_messages;
