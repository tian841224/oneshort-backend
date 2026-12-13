-- 用途：保留帳號在隊期間的聊天起點，並提供隊伍查詢最後活動的時間與訊息編號。
-- +goose Up
CREATE VIEW messaging.party_chat_activity_v AS
SELECT channel_id AS party_id, created_at, id AS message_id
FROM messaging.chat_messages
WHERE channel_type = 'PARTY';

CREATE INDEX chat_messages_party_id_idx
    ON messaging.chat_messages (channel_id, id DESC) WHERE channel_type = 'PARTY';

ALTER TABLE party.party_members
    ADD COLUMN chat_after_id bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT party_members_chat_after_id_ck CHECK (
        chat_after_id >= 0 AND (character_id IS NOT NULL OR chat_after_id = 0)
    );

-- 降版後重新啟用時，無從還原每次入隊的起點。保留訊息，但不開放回讀未知歸屬期間的對話。
UPDATE party.party_members AS m
SET chat_after_id = a.last_id
FROM (
    SELECT party_id, max(message_id) AS last_id
    FROM messaging.party_chat_activity_v
    GROUP BY party_id
) AS a
WHERE m.party_id = a.party_id AND m.character_id IS NOT NULL AND m.left_at IS NULL;

-- +goose Down
ALTER TABLE party.party_members DROP COLUMN chat_after_id;
DROP INDEX messaging.chat_messages_party_id_idx;
DROP VIEW messaging.party_chat_activity_v;
