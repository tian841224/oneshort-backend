-- 用途：兩個帳號只共用一個私訊房間，離開狀態獨立於訊息保存期限。
-- +goose Up
-- 結束的訪客不能再登入，清除帳號時也不必為他建立新的外鍵參照。
CREATE VIEW identity.direct_peers_v AS
SELECT id FROM identity.accounts WHERE guest_expired_at IS NULL AND merged_into IS NULL;

CREATE TABLE messaging.direct_rooms (
    id uuid CONSTRAINT direct_rooms_pk PRIMARY KEY,
    low_account_id uuid CONSTRAINT direct_rooms_low_account_fk REFERENCES identity.accounts(id) ON DELETE SET NULL,
    high_account_id uuid CONSTRAINT direct_rooms_high_account_fk REFERENCES identity.accounts(id) ON DELETE SET NULL,
    low_character_id uuid CONSTRAINT direct_rooms_low_character_fk REFERENCES identity.characters(id) ON DELETE SET NULL,
    high_character_id uuid CONSTRAINT direct_rooms_high_character_fk REFERENCES identity.characters(id) ON DELETE SET NULL,
    low_left boolean NOT NULL DEFAULT false,
    high_left boolean NOT NULL DEFAULT false,
    low_read bigint NOT NULL DEFAULT 0,
    high_read bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL,
    CONSTRAINT direct_rooms_pair_uq UNIQUE (low_account_id, high_account_id),
    CONSTRAINT direct_rooms_order_ck CHECK (low_account_id < high_account_id),
    CONSTRAINT direct_rooms_low_ck CHECK (low_left OR (low_account_id IS NOT NULL AND low_character_id IS NOT NULL)),
    CONSTRAINT direct_rooms_high_ck CHECK (high_left OR (high_account_id IS NOT NULL AND high_character_id IS NOT NULL)),
    CONSTRAINT direct_rooms_read_ck CHECK (low_read >= 0 AND high_read >= 0)
);
CREATE INDEX direct_rooms_low_idx ON messaging.direct_rooms (low_account_id, updated_at DESC, id DESC);
CREATE INDEX direct_rooms_high_idx ON messaging.direct_rooms (high_account_id, updated_at DESC, id DESC);
CREATE INDEX direct_rooms_low_character_idx ON messaging.direct_rooms (low_character_id);
CREATE INDEX direct_rooms_high_character_idx ON messaging.direct_rooms (high_character_id);

ALTER TABLE messaging.chat_messages
    DROP CONSTRAINT chat_messages_channel_ck,
    ADD CONSTRAINT chat_messages_channel_ck CHECK (
        (channel_type = 'LOBBY' AND channel_id IS NULL)
        OR (channel_type IN ('PARTY', 'GUILD', 'DIRECT') AND channel_id IS NOT NULL)
    );
CREATE INDEX chat_messages_direct_idx ON messaging.chat_messages (channel_id, id DESC)
    WHERE channel_type = 'DIRECT';

-- +goose Down
-- 避免降版悄悄解除永久禁止關係，即使所有訊息都已到期。
-- 先等並行開房提交，直到降版結束都不能再插入新房間。
LOCK TABLE messaging.direct_rooms IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM messaging.direct_rooms) THEN
        RAISE EXCEPTION 'direct rooms still exist';
    END IF;
END $$;
-- +goose StatementEnd
DROP INDEX messaging.chat_messages_direct_idx;
ALTER TABLE messaging.chat_messages
    DROP CONSTRAINT chat_messages_channel_ck,
    ADD CONSTRAINT chat_messages_channel_ck CHECK (
        (channel_type = 'LOBBY' AND channel_id IS NULL)
        OR (channel_type IN ('PARTY', 'GUILD') AND channel_id IS NOT NULL)
    );
DROP TABLE messaging.direct_rooms;
DROP VIEW identity.direct_peers_v;
