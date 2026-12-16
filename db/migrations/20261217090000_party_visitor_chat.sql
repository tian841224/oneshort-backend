-- 用途：記錄看房者的隊聊起點。空值代表尚未取得聊天資格，需要主動進房才會設定。
-- +goose Up
ALTER TABLE party.party_visitors
    ADD COLUMN chat_after_id bigint,
    ADD CONSTRAINT party_visitors_chat_after_id_ck CHECK (chat_after_id IS NULL OR chat_after_id >= 0);

-- +goose Down
ALTER TABLE party.party_visitors DROP COLUMN chat_after_id;
