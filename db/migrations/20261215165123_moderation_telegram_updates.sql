-- 用途：只記錄已處理的更新編號及收件時間，不保存 Telegram 訊息內容。

-- +goose Up
CREATE TABLE moderation.telegram_updates (
    update_id   bigint      NOT NULL,
    received_at timestamptz NOT NULL,
    CONSTRAINT telegram_updates_pk PRIMARY KEY (update_id),
    CONSTRAINT telegram_updates_id_ck CHECK (update_id > 0)
);

CREATE INDEX telegram_updates_received_idx ON moderation.telegram_updates (received_at, update_id);

-- +goose Down
DROP TABLE moderation.telegram_updates;
